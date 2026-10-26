// Product search — implements GET /products/search?q= from product-search.yaml.
//
// The workload is deliberately fixed-cost: every request checks exactly
// PRODUCTS_PER_SEARCH products, matched or not, so the time per request does
// not depend on the query string. That simulates work you cannot optimise
// away (running a model, processing a frame) and makes the only remaining
// variable the number of requests per second — which is a CPU question.
package main

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// Total products held in memory, to give the service a realistic
	// memory footprint.
	totalProducts = 100000

	// Products EXAMINED per search — not products matched. Checking a fixed
	// number is what keeps the cost per request constant: a "find 100
	// matches" loop would scan all 100,000 for a query that matches nothing.
	productsPerSearch = 100

	// Cap on returned results, per the spec's maximum of 20.
	maxResults = 20
)

// Category names live here rather than on each Product: a Product carries
// only category_id, so searching category *names* needs this lookup. Storing
// the name per product would duplicate five strings 20,000 times each — the
// same reason a database keeps a categories table instead of a name column.
var categories = []string{"Electronics", "Books", "Home", "Garden", "Toys"}

// Brand pool for generated names.
var brands = []string{"Alpha", "Beta", "Gamma", "Delta", "Omega", "Sigma", "Zeta"}

// Lowercased once at startup so the hot loop does no case conversion on the
// product side — only the query gets lowercased, once per request.
var categoriesLower []string

func init() {
	categoriesLower = make([]string, len(categories))
	for i, c := range categories {
		categoriesLower[i] = strings.ToLower(c)
	}
}

// ------------------------------------------------------------- generation

// generateProducts fills the store with totalProducts synthetic products.
//
// Names are genuinely distinct (the ID is in the string), so they need
// per-product storage. Categories repeat every len(categories), so only the
// id is stored and the name is looked up.
func generateProducts(s *store) {
	start := time.Now()

	names := make([]string, totalProducts)
	namesLower := make([]string, totalProducts)

	for i := 0; i < totalProducts; i++ {
		id := int32(i + 1) // product_id has minimum 1 in the schema

		brand := brands[i%len(brands)]
		name := fmt.Sprintf("Product %s %d", brand, id)
		names[i] = name
		namesLower[i] = strings.ToLower(name)

		// Modulo rather than random: an exactly even split means the first
		// productsPerSearch products always contain the same mix, so every
		// request does identical work. Random would add noise to the latency
		// measurements for no benefit.
		catID := int32(i % len(categories))

		s.products.Store(id, Product{
			ProductID:    i32(id),
			SKU:          str(fmt.Sprintf("SKU-%s-%d", strings.ToUpper(brand[:3]), id)),
			Manufacturer: str(brand + " Corporation"),
			CategoryID:   i32(catID),
			Weight:       i32(int32((i * 37) % 5000)),
			SomeOtherID:  i32(id),
		})
	}

	// Plain slices, not sync.Map: these are written once here and only read
	// afterwards. A slice that is never written after startup is safe for any
	// number of goroutines to read concurrently, and costs nothing to access.
	s.names = names
	s.namesLower = namesLower

	log.Printf(`{"msg":"generated products","count":%d,"took_ms":%d}`,
		totalProducts, time.Since(start).Milliseconds())
}

// ---------------------------------------------------------------- response

type searchResponse struct {
	Products   []Product `json:"products"`
	TotalFound int       `json:"total_found"`
	SearchTime string    `json:"search_time"`
}

// ----------------------------------------------------------------- handler

func searchProducts(s *store) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		// ?q=Electro — a query parameter, unlike HW5's path parameter.
		q := c.Query("q")

		if q == "" {
			sendError(c, http.StatusBadRequest, "INVALID_INPUT",
				"The provided input data is invalid", "q is required")
			return
		}
		if len(q) > 100 {
			sendError(c, http.StatusBadRequest, "INVALID_INPUT",
				"The provided input data is invalid",
				"q must be between 1 and 100 characters")
			return
		}

		// Lowercased once; the stored names and categories are already
		// lowercase, so the loop below does no case conversion at all.
		needle := strings.ToLower(q)

		results := make([]Product, 0, maxResults)

		// Exactly productsPerSearch iterations, every time. The loop does NOT
		// stop early when maxResults is reached — only the append is capped.
		// Breaking out would make the cost depend on how common the query is,
		// which is precisely the variability this experiment removes.
		for i := 0; i < productsPerSearch; i++ {
			id := int32(i + 1)

			v, ok := s.products.Load(id)
			if !ok {
				continue
			}
			p := v.(Product)

			// Two containment checks per product: the name, and the category
			// name looked up from the id. This is the fixed work per item.
			nameHit := strings.Contains(s.namesLower[i], needle)
			catHit := strings.Contains(categoriesLower[*p.CategoryID], needle)

			if (nameHit || catHit) && len(results) < maxResults {
				results = append(results, p)
			}
		}

		writeSearchResponse(c, results, time.Since(start))
	}
}

func writeSearchResponse(c *gin.Context, results []Product, elapsed time.Duration) {
	c.JSON(http.StatusOK, searchResponse{
		Products:   results,
		TotalFound: len(results),
		// Duration.String() already produces the spec's format ("1.2ms").
		// Reporting the server's own time lets it be compared against the
		// client's round trip — the gap is the network.
		SearchTime: elapsed.String(),
	})
}