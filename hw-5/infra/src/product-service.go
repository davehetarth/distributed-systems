// Product API — implements the Products section of api.yaml.
//
//	GET  /products/{productId}          -> 200 Product | 404 | 500
//	POST /products/{productId}/details  -> 204        | 400 | 404 | 500
//
// Storage is an in-memory map guarded by an RWMutex. The workload is
// read-heavy (GETs dominate in any real catalogue), so readers share the
// lock and only writers are exclusive.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// ---------------------------------------------------------------- schemas

// Product mirrors the Product schema in api.yaml.
// Pointers are used so that a missing field is distinguishable from a zero
// value: without this, {"weight": 0} and a body omitting "weight" entirely
// would both arrive as 0, and we could not return 400 for the second.
type Product struct {
	ProductID    *int32  `json:"product_id"`
	SKU          *string `json:"sku"`
	Manufacturer *string `json:"manufacturer"`
	CategoryID   *int32  `json:"category_id"`
	Weight       *int32  `json:"weight"`
	SomeOtherID  *int32  `json:"some_other_id"`
}

// APIError mirrors the Error schema. `error` and `message` are required by
// the spec; `details` is optional and omitted when empty.
type APIError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Details string `json:"details,omitempty"`
}

func sendError(c *gin.Context, status int, code, message, details string) {
	c.JSON(status, APIError{Error: code, Message: message, Details: details})
}

// ---------------------------------------------------------------- storage

type store struct {
	mu       sync.RWMutex
	products map[int32]Product
}

func newStore() *store {
	s := &store{products: make(map[int32]Product)}
	// Seeded because api.yaml defines no endpoint that creates a product:
	// POST .../details returns 404 for an unknown ID, so it updates rather
	// than creates. Without seed data every endpoint would return 404.
	for _, p := range []Product{
		{i32(1), str("ABC-123-XYZ"), str("Acme Corporation"), i32(456), i32(1250), i32(789)},
		{i32(2), str("DEF-456-UVW"), str("Globex"), i32(457), i32(800), i32(790)},
		{i32(3), str("GHI-789-RST"), str("Initech"), i32(458), i32(0), i32(791)},
	} {
		s.products[*p.ProductID] = p
	}
	return s
}

func (s *store) get(id int32) (Product, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.products[id]
	return p, ok
}

func (s *store) exists(id int32) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.products[id]
	return ok
}

func (s *store) put(id int32, p Product) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.products[id] = p
}

// ------------------------------------------------------------- validation

// validate checks every constraint the Product schema declares. Written by
// hand rather than using Gin's binding tags so each failure produces a
// specific `details` string, which is what the Error schema is for.
func validate(p Product) string {
	switch {
	case p.ProductID == nil:
		return "product_id is required"
	case *p.ProductID < 1:
		return "product_id must be >= 1"

	case p.SKU == nil:
		return "sku is required"
	case len(*p.SKU) < 1 || len(*p.SKU) > 100:
		return "sku must be between 1 and 100 characters"

	case p.Manufacturer == nil:
		return "manufacturer is required"
	case len(*p.Manufacturer) < 1 || len(*p.Manufacturer) > 200:
		return "manufacturer must be between 1 and 200 characters"

	case p.CategoryID == nil:
		return "category_id is required"
	case *p.CategoryID < 1:
		return "category_id must be >= 1"

	// Note: weight allows 0, unlike the other integer fields.
	case p.Weight == nil:
		return "weight is required"
	case *p.Weight < 0:
		return "weight must be >= 0"

	case p.SomeOtherID == nil:
		return "some_other_id is required"
	case *p.SomeOtherID < 1:
		return "some_other_id must be >= 1"
	}
	return ""
}

// --------------------------------------------------------------- handlers

// chaosID, when chaos mode is enabled, forces the 500 path so that every
// response code in the spec can be demonstrated. Off unless ENABLE_CHAOS=true.
const chaosID = 999999

func chaosEnabled() bool { return os.Getenv("ENABLE_CHAOS") == "true" }

func getProduct(s *store) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parsePathID(c)
		if !ok {
			return
		}

		if chaosEnabled() && id == chaosID {
			sendError(c, http.StatusInternalServerError, "INTERNAL_ERROR",
				"An unexpected error occurred", "simulated failure (chaos mode)")
			return
		}

		p, found := s.get(id)
		if !found {
			sendError(c, http.StatusNotFound, "PRODUCT_NOT_FOUND",
				"Product not found", "no product with id "+strconv.Itoa(int(id)))
			return
		}

		c.JSON(http.StatusOK, p)
	}
}

func addProductDetails(s *store) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parsePathID(c)
		if !ok {
			return
		}

		if chaosEnabled() && id == chaosID {
			sendError(c, http.StatusInternalServerError, "INTERNAL_ERROR",
				"An unexpected error occurred", "simulated failure (chaos mode)")
			return
		}

		var p Product
		// ShouldBindJSON rather than BindJSON: BindJSON writes its own 400
		// response, which would not match the Error schema.
		if err := c.ShouldBindJSON(&p); err != nil {
			sendError(c, http.StatusBadRequest, "INVALID_INPUT",
				"The provided input data is invalid", "malformed JSON body")
			return
		}

		if details := validate(p); details != "" {
			sendError(c, http.StatusBadRequest, "INVALID_INPUT",
				"The provided input data is invalid", details)
			return
		}

		// The spec does not say whether the body's product_id must match the
		// path. Requiring it avoids an ambiguous request.
		if *p.ProductID != id {
			sendError(c, http.StatusBadRequest, "INVALID_INPUT",
				"The provided input data is invalid",
				"product_id in body must match productId in path")
			return
		}

		// 404 before writing: the spec says this endpoint can return "Product
		// not found", so it updates an existing product rather than creating one.
		if !s.exists(id) {
			sendError(c, http.StatusNotFound, "PRODUCT_NOT_FOUND",
				"Product not found", "no product with id "+strconv.Itoa(int(id)))
			return
		}

		s.put(id, p)
		c.Status(http.StatusNoContent) // 204 — no body, per the spec
	}
}

// parsePathID reads productId from the path and enforces the schema's
// integer/minimum-1 constraint. Returns false if it already sent a response.
func parsePathID(c *gin.Context) (int32, bool) {
	raw := c.Param("productId")

	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		sendError(c, http.StatusBadRequest, "INVALID_INPUT",
			"The provided input data is invalid",
			"productId must be an integer, got \""+raw+"\"")
		return 0, false
	}
	if n < 1 {
		sendError(c, http.StatusBadRequest, "INVALID_INPUT",
			"The provided input data is invalid",
			"productId must be >= 1")
		return 0, false
	}
	return int32(n), true
}

// ------------------------------------------------------------ middleware

// requestLogger emits one structured JSON line per request carrying the RED
// signals: which endpoint, what status, how long. Same data as the Prometheus
// metrics, recoverable after the fact when nobody had a dashboard open.
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next() // run the handler, then come back here

		entry := map[string]any{
			"ts":          start.UTC().Format(time.RFC3339Nano),
			"method":      c.Request.Method,
			"path":        c.FullPath(), // the route template, not the literal URL
			"status":      c.Writer.Status(),
			"duration_ms": float64(time.Since(start).Microseconds()) / 1000.0,
			"client_ip":   c.ClientIP(),
		}
		line, _ := json.Marshal(entry)
		log.Println(string(line))
	}
}

// ------------------------------------------------------------------ main

func main() {
	gin.SetMode(gin.ReleaseMode)
	log.SetFlags(0) // the JSON line carries its own timestamp

	s := newStore()

	router := gin.New()
	router.Use(gin.Recovery(), prometheusMiddleware(), requestLogger())

	router.GET("/metrics", metricsHandler())
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	router.GET("/products/:productId", getProduct(s))
	router.POST("/products/:productId/details", addProductDetails(s))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf(`{"msg":"listening","port":%q,"chaos":%v}`, port, chaosEnabled())
	if err := router.Run(":" + port); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}

// helpers for building seed data
func i32(v int32) *int32  { return &v }
func str(v string) *string { return &v }
