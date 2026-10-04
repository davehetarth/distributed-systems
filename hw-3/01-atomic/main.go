package main

import (
	"fmt"
	"sync"
	"sync/atomic"
)

func main() {
	const goroutines = 50
	const increments = 1000
	expected := goroutines * increments

	// --- unsafe: plain int ---
	var plain int
	var wg sync.WaitGroup

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < increments; j++ {
				plain++
			}
		}()
	}
	wg.Wait()

	// --- safe: atomic ---
	var counter atomic.Int64
	var wg2 sync.WaitGroup

	for i := 0; i < goroutines; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			for j := 0; j < increments; j++ {
				counter.Add(1)
			}
		}()
	}
	wg2.Wait()

	fmt.Printf("expected: %d\n", expected)
	fmt.Printf("plain:    %d  (lost %d)\n", plain, expected-plain)
	fmt.Printf("atomic:   %d\n", counter.Load())
}
