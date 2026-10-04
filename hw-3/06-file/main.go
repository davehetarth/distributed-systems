package main

import (
	"bufio"
	"fmt"
	"os"
	"time"
)

const lines = 100000

func unbuffered(path string) time.Duration {
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	start := time.Now()
	for i := 0; i < lines; i++ {
		f.Write([]byte(fmt.Sprintf("line %d\n", i)))
	}
	return time.Since(start)
}

func buffered(path string) time.Duration {
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	w := bufio.NewWriter(f)

	start := time.Now()
	for i := 0; i < lines; i++ {
		w.WriteString(fmt.Sprintf("line %d\n", i))
	}
	w.Flush()
	return time.Since(start)
}

func main() {
	u := unbuffered("unbuffered.txt")
	b := buffered("buffered.txt")

	fmt.Printf("lines:      %d\n", lines)
	fmt.Printf("unbuffered: %v\n", u)
	fmt.Printf("buffered:   %v\n", b)
	fmt.Printf("speedup:    %.1fx\n", float64(u)/float64(b))
}
