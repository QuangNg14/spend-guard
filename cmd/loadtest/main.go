// Command loadtest measures POST /api/transactions latency at a fixed concurrency. SPEND_GUARD_TOKEN must hold
// an admin's token.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/QuangNg14/spend-guard/policy"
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
	budget := flag.Int64("budget", 0, "first give every category this monthly budget in dollars; 0 changes nothing")
	flag.Parse()

	run := time.Now().UnixNano()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *c}}
	if *budget > 0 {
		if err := setBudgets(client, *url, *budget*100); err != nil {
			log.Fatal(err)
		}
	}
	send := func(i int) (time.Duration, string) {
		r := rand.New(rand.NewPCG(uint64(i), 7))
		s := spends[r.IntN(len(spends))]
		body, _ := json.Marshal(map[string]any{
			"id": fmt.Sprintf("load-%d-%d", run, i), "merchant": s.merchant, "category": s.category,
			"amountCents": 100 + r.Int64N(s.maxCents), "currency": "USD",
		})
		req, err := http.NewRequest("POST", *url+"/api/transactions", bytes.NewReader(body))
		if err != nil {
			log.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+os.Getenv("SPEND_GUARD_TOKEN"))
		start := time.Now()
		resp, err := client.Do(req)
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

func setBudgets(client *http.Client, url string, cents int64) error {
	do := func(method string, in, out any) error {
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		req, err := http.NewRequest(method, url+"/api/policy", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+os.Getenv("SPEND_GUARD_TOKEN"))
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s policy: status %d", method, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	var p policy.Policy
	if err := do("GET", nil, &p); err != nil {
		return err
	}
	for category := range p.CategoryLimits {
		p.MonthlyBudgets[category] = cents
	}
	return do("PUT", struct {
		BaseVersion int64 `json:"baseVersion"`
		policy.Policy
	}{p.Version, p}, &p)
}
