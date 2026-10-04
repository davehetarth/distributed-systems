package main

import (
	"fmt"
	"sync"
	"time"
)

func main() {
	const goroutines = 50
	const writes = 1000

	var m sync.Map
	var wg sync.WaitGroup

	start := time.Now()

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < writes; i++ {
				m.Store(g*1000+i, i)
			}
		}(g)
	}

	wg.Wait()
	elapsed := time.Since(start)

	// sync.Map has no Len() -- you must count by iterating.
	count := 0
	m.Range(func(_, _ any) bool {
		count++
		return true
	})

	fmt.Printf("expected len: %d\n", goroutines*writes)
	fmt.Printf("actual len:   %d\n", count)
	fmt.Printf("elapsed:      %v\n", elapsed)
}
