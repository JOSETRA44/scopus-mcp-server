// Command loadtest drives many concurrent MCP users (each with their own key)
// against a running server and reports latency percentiles and errors.
// Point the server at scripts/fakeelsevier, never at the real Elsevier API.
//
//	go run ./scripts/loadtest -url http://127.0.0.1:8080/mcp -users 1000 -tenants 200 -duration 30s
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:8080/mcp", "MCP endpoint")
	users := flag.Int("users", 1000, "concurrent virtual users")
	tenants := flag.Int("tenants", 200, "distinct API keys")
	topics := flag.Int("topics", 50, "distinct queries per tenant (controls cache hit rate)")
	duration := flag.Duration("duration", 30*time.Second, "test duration")
	flag.Parse()

	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *users, MaxConnsPerHost: *users}, Timeout: 60 * time.Second}
	var (
		mu        sync.Mutex
		latencies []time.Duration
		ok, fail  atomic.Int64
		statuses  sync.Map
	)
	deadline := time.Now().Add(*duration)
	var wg sync.WaitGroup
	for u := 0; u < *users; u++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("load-user-%d", u%*tenants)
			for i := 0; time.Now().Before(deadline); i++ {
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"scopus_search","arguments":{"query":"TITLE(topic%d)","count":5}}}`, i, (u+i)%*topics)
				req, _ := http.NewRequest("POST", *url, bytes.NewBufferString(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
				req.Header.Set("X-Scopus-Api-Key", key)
				start := time.Now()
				resp, err := client.Do(req)
				d := time.Since(start)
				if err != nil {
					fail.Add(1)
					statuses.Store("transport-error", true)
					continue
				}
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != 200 || bytes.Contains(b, []byte(`"isError":true`)) {
					fail.Add(1)
					statuses.Store(fmt.Sprintf("%d %.120s", resp.StatusCode, b), true)
					continue
				}
				ok.Add(1)
				mu.Lock()
				latencies = append(latencies, d)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	pct := func(p float64) time.Duration {
		if len(latencies) == 0 {
			return 0
		}
		return latencies[int(float64(len(latencies)-1)*p)]
	}
	total := ok.Load() + fail.Load()
	fmt.Printf("users=%d tenants=%d duration=%s\n", *users, *tenants, *duration)
	fmt.Printf("requests=%d ok=%d failed=%d (%.2f%%) throughput=%.0f req/s\n",
		total, ok.Load(), fail.Load(), 100*float64(fail.Load())/float64(max(total, 1)), float64(total)/duration.Seconds())
	fmt.Printf("latency p50=%s p90=%s p99=%s max=%s\n", pct(.5), pct(.9), pct(.99), pct(1))
	statuses.Range(func(k, _ any) bool { fmt.Println("failure sample:", k); return true })
}
