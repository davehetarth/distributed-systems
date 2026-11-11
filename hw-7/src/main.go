// Order receiver: the front door of the e-commerce platform.
//
//	POST /orders/sync   -> verify payment inline (3 s), return 200
//	POST /orders/async  -> publish to SNS, return 202 immediately
//	GET  /health        -> 200
//
// The two endpoints do the same amount of work. The difference is only WHEN
// the customer is told, which is the whole point of the assignment: payment
// verification cannot be made faster, so the only thing left to change is
// whether the customer waits for it.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------- schemas

type Item struct {
	SKU      string  `json:"sku"`
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
}

type Order struct {
	OrderID    string    `json:"order_id"`
	CustomerID int       `json:"customer_id"`
	Status     string    `json:"status"` // pending, processing, completed
	Items      []Item    `json:"items"`
	CreatedAt  time.Time `json:"created_at"`
}

// orderRequest is what a client posts: the order without the fields we assign.
type orderRequest struct {
	CustomerID int    `json:"customer_id"`
	Items      []Item `json:"items"`
}

// --------------------------------------------------- the payment bottleneck

// paymentSlots limits how many payment verifications run at once.
//
// This is the crux of the simulation. A bare time.Sleep would NOT create a
// bottleneck: Go parks the sleeping goroutine and runs others, so 100
// concurrent requests would all sleep in parallel and all finish in 3 s —
// an apparent throughput of 33/s rather than the 0.33/s we are modelling.
//
// A buffered channel of capacity N is a counting semaphore: only N goroutines
// can hold a slot, and the rest block until one is released. Capacity 1 gives
// exactly one payment per 3 seconds.
//
// Capacity is PAYMENT_CONCURRENCY so Phase 5 can vary it (1, 5, 20, 100)
// without a code change.
var paymentSlots chan struct{}

// paymentDelay is how long one verification takes. Fixed at 3 s by the brief.
var paymentDelay = 3 * time.Second

// Counters for the /stats endpoint, so throughput can be read from the
// service itself rather than inferred only from the load generator.
var (
	syncAccepted  atomic.Int64
	syncCompleted atomic.Int64
	asyncAccepted atomic.Int64
	inPayment     atomic.Int64
)

// verifyPayment blocks until a payment slot is free, then takes paymentDelay.
func verifyPayment(ctx context.Context) error {
	select {
	case paymentSlots <- struct{}{}:
		// got a slot
	case <-ctx.Done():
		// the client gave up before we ever started
		return ctx.Err()
	}
	defer func() { <-paymentSlots }()

	inPayment.Add(1)
	defer inPayment.Add(-1)

	select {
	case <-time.After(paymentDelay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---------------------------------------------------------------- handlers

func newOrder(req orderRequest) Order {
	return Order{
		OrderID:    uuid.NewString(),
		CustomerID: req.CustomerID,
		Status:     "pending",
		Items:      req.Items,
		CreatedAt:  time.Now().UTC(),
	}
}

// handleSync verifies payment inline. The customer waits the full 3 s, and
// waits longer still when the payment slot is busy.
func handleSync(w http.ResponseWriter, r *http.Request) {
	var req orderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	order := newOrder(req)
	syncAccepted.Add(1)

	order.Status = "processing"
	if err := verifyPayment(r.Context()); err != nil {
		// The client disconnected or timed out while queued for payment.
		writeError(w, http.StatusGatewayTimeout, "payment verification timed out")
		return
	}

	order.Status = "completed"
	syncCompleted.Add(1)
	writeJSON(w, http.StatusOK, order)
}

// handleAsync publishes the order and returns at once. The work is identical;
// only the customer's wait changes — from 3 s to a few milliseconds.
func handleAsync(snsClient *sns.Client, topicARN string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req orderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}

		order := newOrder(req)
		body, err := json.Marshal(order)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not encode order")
			return
		}

		_, err = snsClient.Publish(r.Context(), &sns.PublishInput{
			TopicArn: &topicARN,
			Message:  strPtr(string(body)),
		})
		if err != nil {
			// Publishing failed, so the order is NOT safely stored anywhere.
			// Telling the customer 202 here would lose the order silently.
			log.Printf(`{"msg":"sns publish failed","order_id":%q,"err":%q}`,
				order.OrderID, err.Error())
			writeError(w, http.StatusServiceUnavailable, "could not accept order")
			return
		}

		asyncAccepted.Add(1)
		// 202 Accepted, not 200 OK: the order is acknowledged, not completed.
		writeJSON(w, http.StatusAccepted, order)
	}
}

func handleStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"sync_accepted":       syncAccepted.Load(),
		"sync_completed":      syncCompleted.Load(),
		"async_accepted":      asyncAccepted.Load(),
		"in_payment":          inPayment.Load(),
		"payment_concurrency": cap(paymentSlots),
		"payment_delay_s":     paymentDelay.Seconds(),
	})
}

// ----------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func strPtr(s string) *string { return &s }

func envInt(name string, fallback int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
		log.Printf(`{"msg":"ignoring invalid %s","value":%q}`, name, v)
	}
	return fallback
}

// -------------------------------------------------------------- middleware

// requestLogger emits one JSON line per request: endpoint, status, duration.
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

// ------------------------------------------------------------------- main

func main() {
	log.SetFlags(0) // the JSON lines carry their own timestamp

	concurrency := envInt("PAYMENT_CONCURRENCY", 1)
	paymentSlots = make(chan struct{}, concurrency)

	topicARN := os.Getenv("SNS_TOPIC_ARN")

	var snsClient *sns.Client
	if topicARN != "" {
		cfg, err := config.LoadDefaultConfig(context.Background())
		if err != nil {
			log.Fatalf("loading AWS config: %v", err)
		}
		snsClient = sns.NewFromConfig(cfg)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /stats", handleStats)
	mux.HandleFunc("POST /orders/sync", handleSync)

	if snsClient != nil {
		mux.HandleFunc("POST /orders/async", handleAsync(snsClient, topicARN))
	} else {
		// Running locally with no topic: say so clearly rather than failing
		// with an opaque AWS error on the first request.
		mux.HandleFunc("POST /orders/async", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusServiceUnavailable,
				"SNS_TOPIC_ARN is not set; the async endpoint is disabled")
		})
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf(`{"msg":"listening","port":%q,"payment_concurrency":%d,"sns":%v}`,
		port, concurrency, snsClient != nil)

	srv := &http.Server{
		Addr:    ":" + port,
		Handler: requestLogger(mux),
		// No WriteTimeout: a sync request legitimately takes 3 s or more while
		// queued for a payment slot, and cutting it off would hide the very
		// behaviour we are trying to measure.
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server failed: %v", err)
	}
	fmt.Println()
}
