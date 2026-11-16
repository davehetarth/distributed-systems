// HW8 Step I: shopping cart API backed by Amazon RDS MySQL.
//
//	POST /shopping-carts              201, create a cart
//	GET  /shopping-carts/{id}         200, cart plus items (one LEFT JOIN)
//	POST /shopping-carts/{id}/items   204, add or increase one product
//	GET  /customers/{id}/shopping-carts  200, customer history
//	GET  /health                      200
//	GET  /stats                       200, connection-pool counters
//
// Every response carries a Server-Timing header with the time spent inside
// the store. That separation matters: the assignment requires cart retrieval
// under 50 ms, and from a laptop in Boston the network to us-west-2 alone is
// 30-60 ms. Without measuring the database call separately there is no way to
// say whether a 55 ms response means a slow query or a long cable.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// schemaSQL is compiled into the binary, so the container needs no extra file
// and no mysql client. RDS sits in a private subnet with no public endpoint,
// which means the schema cannot be applied from a laptop at all: the service
// that can already reach the database is the natural place to do it.
//
//go:embed schema.sql
var schemaSQL string

// applySchema runs each statement in schema.sql.
//
// Every statement is CREATE TABLE IF NOT EXISTS, so this is idempotent and two
// tasks starting at the same moment cannot conflict — which matters because
// the service runs 2 tasks and both boot together.
//
// Statements are split on ";\n\n" rather than on ";" alone: a semicolon
// inside a comment would break the naive split.
func applySchema(ctx context.Context, db *sql.DB) error {
	for _, stmt := range strings.Split(schemaSQL, ";\n\n") {
		stmt = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
		if stmt == "" || strings.HasPrefix(stmt, "--") && !strings.Contains(stmt, "CREATE") {
			continue
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("applying schema: %w", err)
		}
	}
	return nil
}

// seededProducts is how many rows the products table holds (ids 1..N), so a
// request for product 5000 is a real 404 rather than a foreign-key error.
const seededProducts = 1000

var deadlocks atomic.Int64

// ----------------------------------------------------------------- errors

type apiError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Details string `json:"details,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg, details string) {
	writeJSON(w, status, apiError{Error: code, Message: msg, Details: details})
}

// fail maps a store error to a status code. The real error text goes to the
// log, never to the client: a driver message can disclose schema details.
func fail(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, ErrCartNotFound):
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "shopping cart not found", "")
	case errors.Is(err, ErrProductNotFound):
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "product not found", "")
	case errors.Is(err, context.DeadlineExceeded):
		log.Printf(`{"msg":"timeout","op":%q}`, what)
		writeErr(w, http.StatusGatewayTimeout, "TIMEOUT", "the request took too long", "")
	default:
		if IsDeadlock(err) {
			deadlocks.Add(1)
			log.Printf(`{"msg":"deadlock","op":%q,"total":%d}`, what, deadlocks.Load())
		} else {
			log.Printf(`{"msg":"store error","op":%q,"err":%q}`, what, err.Error())
		}
		writeErr(w, http.StatusInternalServerError, "INTERNAL_ERROR",
			"an internal error occurred", "")
	}
}

// pathInt pulls a named path value and validates it as a positive integer.
// Returns ok=false after writing a 400, so callers just return.
func pathInt(w http.ResponseWriter, r *http.Request, name string) (int, bool) {
	raw := r.PathValue(name)
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
			"the provided input data is invalid",
			fmt.Sprintf("%s must be a positive integer", name))
		return 0, false
	}
	return n, true
}

// --------------------------------------------------------------- handlers

// timed runs fn, records how long the store call took, and puts it in a
// Server-Timing header so the client can separate database time from network.
func timed(w http.ResponseWriter, fn func() error) error {
	start := time.Now()
	err := fn()
	ms := float64(time.Since(start).Microseconds()) / 1000.0
	w.Header().Set("Server-Timing", fmt.Sprintf("db;dur=%.3f", ms))
	return err
}

func handleCreateCart(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			CustomerID *int `json:"customer_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "body must be valid JSON")
			return
		}
		// A pointer distinguishes "absent" from "sent as 0". The spec says
		// customer_id is required with a minimum of 1, so both are rejected,
		// but only a pointer can tell them apart for the error message.
		if body.CustomerID == nil {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "customer_id is required")
			return
		}
		if *body.CustomerID < 1 {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "customer_id must be at least 1")
			return
		}

		var cart *Cart
		err := timed(w, func() error {
			var e error
			cart, e = store.CreateCart(r.Context(), *body.CustomerID)
			return e
		})
		if err != nil {
			fail(w, err, "create_cart")
			return
		}
		writeJSON(w, http.StatusCreated, cart)
	}
}

func handleGetCart(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathInt(w, r, "id")
		if !ok {
			return
		}

		var cart *Cart
		err := timed(w, func() error {
			var e error
			cart, e = store.GetCart(r.Context(), id)
			return e
		})
		if err != nil {
			fail(w, err, "get_cart")
			return
		}
		writeJSON(w, http.StatusOK, cart)
	}
}

func handleAddItem(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathInt(w, r, "id")
		if !ok {
			return
		}

		var body struct {
			ProductID *int `json:"product_id"`
			Quantity  *int `json:"quantity"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "body must be valid JSON")
			return
		}
		if body.ProductID == nil || *body.ProductID < 1 {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "product_id must be a positive integer")
			return
		}
		if body.Quantity == nil || *body.Quantity < 1 {
			writeErr(w, http.StatusBadRequest, "INVALID_INPUT",
				"the provided input data is invalid", "quantity must be a positive integer")
			return
		}

		err := timed(w, func() error {
			return store.AddItem(r.Context(), id, *body.ProductID, *body.Quantity)
		})
		if err != nil {
			fail(w, err, "add_items")
			return
		}
		// 204 No Content, per the HW5 OpenAPI spec.
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleCustomerCarts(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathInt(w, r, "id")
		if !ok {
			return
		}
		limit := 50
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}

		var carts []Cart
		err := timed(w, func() error {
			var e error
			carts, e = store.CustomerCarts(r.Context(), id, limit)
			return e
		})
		if err != nil {
			fail(w, err, "customer_carts")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"customer_id":    id,
			"shopping_carts": carts,
		})
	}
}

// -------------------------------------------------------------- bootstrap

func envStr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func envInt(name string, fallback int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
		log.Printf(`{"msg":"ignoring invalid %s","value":%q}`, name, v)
	}
	return fallback
}

// seedProducts fills the products table with ids 1..seededProducts. Idempotent,
// so a redeploy or a second task starting does not fail on duplicates.
func seedProducts(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM products`).Scan(&n); err != nil {
		return err
	}
	if n >= seededProducts {
		return nil
	}

	brands := []string{"Alpha", "Beta", "Gamma", "Delta", "Omega", "Sigma", "Zeta"}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx,
		`INSERT IGNORE INTO products
		   (product_id, sku, manufacturer, category_id, weight, some_other_id)
		 VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i := 1; i <= seededProducts; i++ {
		brand := brands[i%len(brands)]
		_, err := stmt.ExecContext(ctx, i,
			fmt.Sprintf("SKU-%s-%d", brand[:3], i),
			brand+" Corporation",
			(i%5)+1, // category_id: the spec requires a minimum of 1
			100+i,
			i)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func main() {
	log.SetFlags(0)

	kind := envStr("STORE", "mysql")
	poolSize := envInt("DB_POOL_SIZE", 10)
	// Lock ordering in AddItem. Default on; set DB_LOCK_CART_FIRST=false to
	// reproduce the deadlock the naive transaction causes.
	lockCartFirst := envStr("DB_LOCK_CART_FIRST", "true") != "false"

	var store Store

	switch kind {
	case "memory":
		store = newMemStore()
		log.Printf(`{"msg":"store ready","store":"memory"}`)

	default:
		dsn := os.Getenv("DB_DSN")
		if dsn == "" {
			log.Fatal("DB_DSN is required when STORE=mysql")
		}
		// parseTime makes the driver return DATE/TIMESTAMP as time.Time rather
		// than []byte; loc=UTC keeps them in UTC instead of the server's zone.
		if !containsAny(dsn, "parseTime=") {
			sep := "?"
			if containsAny(dsn, "?") {
				sep = "&"
			}
			dsn += sep + "parseTime=true&loc=UTC"
		}

		ms, err := openMySQL(dsn, poolSize, poolSize, lockCartFirst)
		if err != nil {
			log.Fatalf("mysql: %v", err)
		}
		defer ms.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := applySchema(ctx, ms.db); err != nil {
			log.Fatalf("schema: %v", err)
		}
		log.Printf(`{"msg":"schema applied"}`)

		if err := seedProducts(ctx, ms.db); err != nil {
			log.Printf(`{"msg":"seeding products failed","err":%q}`, err.Error())
		}
		cancel()

		store = ms
		log.Printf(`{"msg":"store ready","store":"mysql","pool":%d,"lock_cart_first":%v}`,
			poolSize, lockCartFirst)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		s := store.Stats()
		s["deadlocks"] = deadlocks.Load()
		writeJSON(w, http.StatusOK, s)
	})
	mux.HandleFunc("POST /shopping-carts", handleCreateCart(store))
	mux.HandleFunc("GET /shopping-carts/{id}", handleGetCart(store))
	mux.HandleFunc("POST /shopping-carts/{id}/items", handleAddItem(store))
	mux.HandleFunc("GET /customers/{id}/shopping-carts", handleCustomerCarts(store))

	port := envStr("PORT", "8080")
	log.Printf(`{"msg":"listening","port":%q}`, port)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           requestLogger(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}

func containsAny(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// -------------------------------------------------------------- middleware

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		entry := map[string]any{
			"ts":          start.UTC().Format(time.RFC3339Nano),
			"method":      r.Method,
			"path":        r.URL.Path,
			"status":      rec.status,
			"duration_ms": float64(time.Since(start).Microseconds()) / 1000.0,
			"db_timing":   rec.Header().Get("Server-Timing"),
		}
		line, _ := json.Marshal(entry)
		log.Println(string(line))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
