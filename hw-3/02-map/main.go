package main

import (
	"fmt"
	"sync"
	"time"
)

func main() {
	const goroutines = 50
	const writes = 1000

	m := make(map[int]int)
	var wg sync.WaitGroup

	start := time.Now()

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < writes; i++ {
				m[g*1000+i] = i
			}
		}(g)
	}

	wg.Wait()
	elapsed := time.Since(start)

	fmt.Printf("expected len: %d\n", goroutines*writes)
	fmt.Printf("actual len:   %d\n", len(m))
	fmt.Printf("elapsed:      %v\n", elapsed)
}
