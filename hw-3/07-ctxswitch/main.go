package main

import (
	"fmt"
	"runtime"
	"sync"
	"time"
)

const roundTrips = 1000000

func pingPong() time.Duration {
	ping := make(chan struct{})
	pong := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)

	start := time.Now()

	// goroutine A: send on ping, wait on pong
	go func() {
		defer wg.Done()
		for i := 0; i < roundTrips; i++ {
			ping <- struct{}{} 
			<-pong
		}
	}()

	// goroutine B: wait on ping, send on pong
	go func() {
		defer wg.Done()
		for i := 0; i < roundTrips; i++ {
			<-ping
			pong <- struct{}{}
		}
	}()

	wg.Wait()
	return time.Since(start)
}

func main() {
	fmt.Printf("CPUs available: %d\n", runtime.NumCPU())
	fmt.Printf("round trips:    %d\n\n", roundTrips)

	runtime.GOMAXPROCS(1)
	d1 := pingPong()
	per1 := d1.Nanoseconds() / (2 * roundTrips)
	fmt.Printf("GOMAXPROCS=1:   %v total, %d ns per switch\n", d1, per1)

	runtime.GOMAXPROCS(runtime.NumCPU())
	dN := pingPong()
	perN := dN.Nanoseconds() / (2 * roundTrips)
	fmt.Printf("GOMAXPROCS=%d:   %v total, %d ns per switch\n", runtime.NumCPU(), dN, perN)

	fmt.Printf("\nratio: %.2fx\n", float64(dN)/float64(d1))
}
