// Prometheus instrumentation for the RED signals:
//
//	Rate     — requests per second, derived from the request counter
//	Errors   — the share of those requests with a 4xx/5xx status
//	Duration — p50/p95 latency, from the histogram
//
// All three come from two metrics. Errors need no separate counter because
// the status code is a label on the request counter, so an error rate is a
// query over data already collected.
package main

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	// A counter only ever increases. Prometheus scrapes its value
	// periodically and computes a rate from the difference between scrapes,
	// which is why the counter itself never needs resetting.
	httpRequests = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total HTTP requests, labelled by method, route and status.",
		},
		[]string{"method", "route", "status"},
	)

	// A histogram puts each observation into a bucket, which is what lets
	// Prometheus estimate percentiles. An average would hide the tail
	// entirely — the thing we most want to see under load.
	httpDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name: "http_request_duration_seconds",
			Help: "HTTP request duration in seconds.",
			// Tuned for this service: a map lookup is microseconds, so the
			// default buckets (starting at 5ms) would put nearly every
			// request in the first bucket and make percentiles meaningless.
			Buckets: []float64{
				0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005,
				0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5,
			},
		},
		[]string{"method", "route", "status"},
	)

	// Tracks concurrent in-flight requests. A gauge can go up and down,
	// unlike a counter. Useful for spotting queue build-up: if this climbs
	// while throughput stays flat, the server is saturated.
	httpInFlight = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "http_requests_in_flight",
			Help: "Requests currently being served.",
		},
	)
)

// prometheusMiddleware records the RED signals for every request.
func prometheusMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		httpInFlight.Inc()

		c.Next() // run the handler, then come back

		httpInFlight.Dec()

		// FullPath is the route template ("/products/:productId"), not the
		// literal URL. Using the literal path would create a new label value
		// per product ID — unbounded cardinality, which is the classic way
		// to make a Prometheus server run out of memory.
		route := c.FullPath()
		if route == "" {
			route = "unmatched" // 404 from the router, no route matched
		}

		labels := prometheus.Labels{
			"method": c.Request.Method,
			"route":  route,
			"status": strconv.Itoa(c.Writer.Status()),
		}

		httpRequests.With(labels).Inc()
		httpDuration.With(labels).Observe(time.Since(start).Seconds())
	}
}

// metricsHandler exposes the /metrics endpoint Prometheus scrapes.
func metricsHandler() gin.HandlerFunc {
	h := promhttp.Handler()
	return func(c *gin.Context) {
		h.ServeHTTP(c.Writer, c.Request)
	}
}
