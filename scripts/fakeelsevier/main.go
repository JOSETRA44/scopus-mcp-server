// Command fakeelsevier is a local stand-in for api.elsevier.com used for load
// and smoke tests. It never contacts Elsevier. Latency is configurable to
// simulate the real API.
//
//	go run ./scripts/fakeelsevier -addr :9090 -latency 150ms
package main

import (
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", ":9090", "listen address")
	latency := flag.Duration("latency", 150*time.Millisecond, "mean simulated upstream latency")
	flag.Parse()

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ELS-APIKey") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// ±50% jitter around the mean.
		time.Sleep(time.Duration(float64(*latency) * (0.5 + rand.Float64())))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Limit", "20000")
		w.Header().Set("X-RateLimit-Remaining", "19999")
		switch {
		case strings.HasPrefix(r.URL.Path, "/content/search/"):
			q := r.URL.Query().Get("query")
			_, _ = fmt.Fprintf(w, `{"search-results":{"opensearch:totalResults":"1000","opensearch:itemsPerPage":"5","opensearch:startIndex":"0","entry":[`+
				`{"dc:identifier":"SCOPUS_ID:1","dc:title":"Result for %s","prism:publicationName":"Nature","prism:coverDate":"2024-01-01","citedby-count":"7"}]}}`,
				strings.ReplaceAll(q, `"`, ``))
		case strings.HasPrefix(r.URL.Path, "/content/abstract/citation-count"):
			_, _ = fmt.Fprint(w, `{"abstract-citations-response":{"result":{"scopus_id":"1","citationcount":"7"}}}`)
		case r.URL.Path == "/content/abstract/citations":
			_, _ = fmt.Fprint(w, `{"abstract-citations-response":{"citeInfoMatrix":{"citeInfoMatrixXML":{"citationMatrix":{"citeCount":"7",`+
				`"columnHeading":[{"@type":"YEAR","$":"2025"},{"@type":"YEAR","$":"2026"}],"citeCountHeader":{"columnValue":["3","4"]}}}}}}`)
		case strings.HasPrefix(r.URL.Path, "/content/abstract/"):
			_, _ = fmt.Fprint(w, `{"abstracts-retrieval-response":{"coredata":{"dc:identifier":"SCOPUS_ID:1","dc:title":"Paper","citedby-count":"7"}}}`)
		case strings.HasPrefix(r.URL.Path, "/content/author/"):
			_, _ = fmt.Fprint(w, `{"author-retrieval-response":[{"coredata":{"dc:identifier":"AUTHOR_ID:1","document-count":"10"},"h-index":"5"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	log.Printf("fake Elsevier listening on %s (latency %s)", *addr, *latency)
	log.Fatal(http.ListenAndServe(*addr, nil))
}
