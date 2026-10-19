// A minimal MapReduce word-counter over S3, exposed as three HTTP endpoints.
// The same binary runs as splitter, mapper, or reducer depending on which
// endpoint is called — one image, one task definition, five running tasks.
//
//	GET /split?bucket=B&key=K&chunks=N  -> {"chunks":["chunks/0",...]}
//	GET /map?bucket=B&key=chunks/0      -> {"output":"counts/0.json"}
//	GET /reduce?bucket=B&keys=a,b,c     -> {"output":"final.json"}
//	GET /health                         -> ok
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var s3c *s3.Client

func main() {
	// In Fargate the task role supplies credentials automatically, so there
	// are no keys in the image. Locally this picks up ~/.aws/credentials.
	cfg, err := config.LoadDefaultConfig(context.TODO())
	if err != nil {
		log.Fatalf("loading AWS config: %v", err)
	}
	s3c = s3.NewFromConfig(cfg)

	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	http.HandleFunc("/split", handleSplit)
	http.HandleFunc("/map", handleMap)
	http.HandleFunc("/reduce", handleReduce)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, nil))
}

// ---------------------------------------------------------------- splitter

type splitResponse struct {
	Chunks     []string `json:"chunks"`
	Bytes      int      `json:"bytes"`
	ChunkSizes []int    `json:"chunk_sizes"`
	ElapsedMs  int64    `json:"elapsed_ms"`
}

func handleSplit(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	bucket := r.URL.Query().Get("bucket")
	key := r.URL.Query().Get("key")
	n, err := strconv.Atoi(r.URL.Query().Get("chunks"))
	if err != nil || n < 1 {
		n = 3
	}
	if bucket == "" || key == "" {
		httpError(w, http.StatusBadRequest, "bucket and key are required")
		return
	}

	data, err := getObject(r.Context(), bucket, key)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "reading %s/%s: %v", bucket, key, err)
		return
	}

	pieces := splitOnWordBoundary(data, n)

	chunks := make([]string, 0, len(pieces))
	sizes := make([]int, 0, len(pieces))
	for i, p := range pieces {
		ck := fmt.Sprintf("chunks/%d.txt", i)
		if err := putObject(r.Context(), bucket, ck, p); err != nil {
			httpError(w, http.StatusInternalServerError, "writing %s: %v", ck, err)
			return
		}
		chunks = append(chunks, ck)
		sizes = append(sizes, len(p))
	}

	writeJSON(w, splitResponse{
		Chunks:     chunks,
		Bytes:      len(data),
		ChunkSizes: sizes,
		ElapsedMs:  time.Since(start).Milliseconds(),
	})
}

// splitOnWordBoundary cuts data into n pieces of roughly equal size, moving
// each cut forward to the next whitespace character. Cutting mid-word would
// invent words that are not in the text ("Hamlet" -> "Ham" + "let").
func splitOnWordBoundary(data []byte, n int) [][]byte {
	if n <= 1 || len(data) == 0 {
		return [][]byte{data}
	}

	target := len(data) / n
	pieces := make([][]byte, 0, n)
	start := 0

	for i := 0; i < n-1; i++ {
		cut := start + target
		if cut >= len(data) {
			break
		}
		// Advance to the next whitespace so the cut lands between words.
		for cut < len(data) && !unicode.IsSpace(rune(data[cut])) {
			cut++
		}
		pieces = append(pieces, data[start:cut])
		start = cut
	}
	pieces = append(pieces, data[start:]) // remainder
	return pieces
}

// ------------------------------------------------------------------ mapper

type mapResponse struct {
	Output     string `json:"output"`
	InputBytes int    `json:"input_bytes"`
	Words      int    `json:"words"`
	Unique     int    `json:"unique"`
	ElapsedMs  int64  `json:"elapsed_ms"`
}

func handleMap(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	bucket := r.URL.Query().Get("bucket")
	key := r.URL.Query().Get("key")
	if bucket == "" || key == "" {
		httpError(w, http.StatusBadRequest, "bucket and key are required")
		return
	}

	data, err := getObject(r.Context(), bucket, key)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "reading %s/%s: %v", bucket, key, err)
		return
	}

	counts := map[string]int{}
	total := 0
	for _, word := range tokenize(string(data)) {
		counts[word]++
		total++
	}

	body, err := json.Marshal(counts)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "encoding counts: %v", err)
		return
	}

	// Name the output after the input so parallel mappers never collide.
	out := "counts/" + strings.NewReplacer("chunks/", "", ".txt", "").Replace(key) + ".json"
	if err := putObject(r.Context(), bucket, out, body); err != nil {
		httpError(w, http.StatusInternalServerError, "writing %s: %v", out, err)
		return
	}

	writeJSON(w, mapResponse{
		Output:     out,
		InputBytes: len(data),
		Words:      total,
		Unique:     len(counts),
		ElapsedMs:  time.Since(start).Milliseconds(),
	})
}

// tokenize lowercases and keeps only letters and apostrophes, so that
// "Hamlet," "hamlet" and "Hamlet" all count as the same word.
func tokenize(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && r != '\''
	})
}

// ----------------------------------------------------------------- reducer

type reduceResponse struct {
	Output     string     `json:"output"`
	Inputs     int        `json:"inputs"`
	TotalWords int        `json:"total_words"`
	Unique     int        `json:"unique"`
	Top10      []wordFreq `json:"top10"`
	ElapsedMs  int64      `json:"elapsed_ms"`
}

type wordFreq struct {
	Word  string `json:"word"`
	Count int    `json:"count"`
}

func handleReduce(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	bucket := r.URL.Query().Get("bucket")
	keys := r.URL.Query().Get("keys")
	if bucket == "" || keys == "" {
		httpError(w, http.StatusBadRequest, "bucket and keys are required")
		return
	}

	final := map[string]int{}
	total := 0
	inputs := strings.Split(keys, ",")

	for _, k := range inputs {
		k = strings.TrimSpace(k)
		data, err := getObject(r.Context(), bucket, k)
		if err != nil {
			httpError(w, http.StatusInternalServerError, "reading %s: %v", k, err)
			return
		}
		var partial map[string]int
		if err := json.Unmarshal(data, &partial); err != nil {
			httpError(w, http.StatusInternalServerError, "parsing %s: %v", k, err)
			return
		}
		// This sum is the whole reduce step: partial counts are additive.
		for word, c := range partial {
			final[word] += c
			total += c
		}
	}

	body, err := json.Marshal(final)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "encoding result: %v", err)
		return
	}
	out := "final.json"
	if err := putObject(r.Context(), bucket, out, body); err != nil {
		httpError(w, http.StatusInternalServerError, "writing %s: %v", out, err)
		return
	}

	writeJSON(w, reduceResponse{
		Output:     out,
		Inputs:     len(inputs),
		TotalWords: total,
		Unique:     len(final),
		Top10:      topN(final, 10),
		ElapsedMs:  time.Since(start).Milliseconds(),
	})
}




func topN(counts map[string]int, n int) []wordFreq {
	all := make([]wordFreq, 0, len(counts))
	for w, c := range counts {
		all = append(all, wordFreq{w, c})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Count != all[j].Count {
			return all[i].Count > all[j].Count
		}
		return all[i].Word < all[j].Word // stable ordering for ties
	})
	if len(all) > n {
		all = all[:n]
	}
	return all
}

// -------------------------------------------------------------- S3 helpers

func getObject(ctx context.Context, bucket, key string) ([]byte, error) {
	out, err := s3c.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &bucket,
		Key:    &key,
	})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}

func putObject(ctx context.Context, bucket, key string, body []byte) error {
	_, err := s3c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &bucket,
		Key:    &key,
		Body:   bytes.NewReader(body),
	})
	return err
}

// ------------------------------------------------------------ HTTP helpers

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Printf("encoding response: %v", err)
	}
}

func httpError(w http.ResponseWriter, code int, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("error: %s", msg)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
