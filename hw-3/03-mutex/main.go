package main

import (
	"fmt"
	"sync"
	"time"
)

// SafeMap wraps a map with a mutex guarding it.
type SafeMap struct {
	mu sync.Mutex
	m  map[int]int
}

func NewSafeMap() *SafeMap {
	return &SafeMap{m: make(map[int]int)}
}

func (s *SafeMap) Set(key, val int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = val
}

func (s *SafeMap) Get(key int) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok
}

func (s *SafeMap) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

func main() {
	const goroutines = 50
	const writes = 1000

	sm := NewSafeMap()
	var wg sync.WaitGroup

	start := time.Now()

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < writes; i++ {
				sm.Set(g*1000+i, i)
			}
		}(g)
	}

	wg.Wait()
	elapsed := time.Since(start)

	fmt.Printf("expected len: %d\n", goroutines*writes)
	fmt.Printf("actual len:   %d\n", sm.Len())
	fmt.Printf("elapsed:      %v\n", elapsed)
}
