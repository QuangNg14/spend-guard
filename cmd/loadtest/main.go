// Command loadtest measures POST /api/transactions latency at a fixed concurrency.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"
)

var spends = []struct {
	merchant, category string
	maxCents           int64
}{
	{"Blue Fern Cafe", "meals", 12000},
	{"Skyline Air", "travel", 80000},
	{"Cloudnest Software", "software", 30000},
	{"Paper & Pine Supply", "office", 20000},
	{"Gem Store", "jewelry", 5000},
}

func main() {
	url := flag.String("url", "http://127.0.0.1:8080", "server base URL")
	n := flag.Int("n", 2000, "measured requests")
	c := flag.Int("c", 16, "concurrent clients")
	flag.Parse()

	run := time.Now().UnixNano()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *c}}
	send := func(i int) (time.Duration, string) {
		r := rand.New(rand.NewPCG(uint64(i), 7))
		s := spends[r.IntN(len(spends))]
		body, _ := json.Marshal(map[string]any{
			"id": fmt.Sprintf("load-%d-%d", run, i), "merchant": s.merchant, "category": s.category,
			"amountCents": 100 + r.Int64N(s.maxCents), "currency": "USD",
		})
		start := time.Now()
		resp, err := client.Post(*url+"/api/transactions", "application/json", bytes.NewReader(body))
		if err != nil {
			log.Fatal(err)
		}
		defer resp.Body.Close()
		var t struct{ Decision struct{ Outcome string } }
		json.NewDecoder(resp.Body).Decode(&t)
		elapsed := time.Since(start)
		if resp.StatusCode != http.StatusCreated {
			log.Fatalf("request %d: status %d", i, resp.StatusCode)
		}
		return elapsed, t.Decision.Outcome
	}

	work := func(from, to int) ([]time.Duration, map[string]int) {
		jobs := make(chan int)
		var mu sync.Mutex
		var latencies []time.Duration
		outcomes := map[string]int{}
		var wg sync.WaitGroup
		for range *c {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					d, o := send(i)
					mu.Lock()
					latencies = append(latencies, d)
					outcomes[o]++
					mu.Unlock()
				}
			}()
		}
		for i := from; i < to; i++ {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		return latencies, outcomes
	}

	work(-200, 0)
	start := time.Now()
	latencies, outcomes := work(0, *n)
	wall := time.Since(start)
	slices.Sort(latencies)
	at := func(p float64) string {
		return fmt.Sprintf("%.1fms", float64(latencies[int(p*float64(len(latencies)))-1].Microseconds())/1000)
	}
	fmt.Printf("concurrency %d, %d requests: p50 %s, p95 %s, p99 %s, %.0f requests/s; outcomes %v\n",
		*c, *n, at(0.50), at(0.95), at(0.99), float64(*n)/wall.Seconds(), outcomes)
}
