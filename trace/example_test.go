package trace_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/nichofons/reqtrace/trace"
)

// Time one request and walk its phases. Durations vary from run to run, so
// this example prints which phases happened rather than how long they took.
func ExampleTracer_Run() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close()

	tr := trace.New(trace.Options{Timeout: 5 * time.Second})
	defer tr.Close()

	res, err := tr.Run(context.Background(), srv.URL)
	if err != nil {
		fmt.Println("failed:", err)
		return
	}
	hop := res.Final()
	fmt.Println(hop.StatusText)
	for _, s := range hop.Spans {
		if s.Skipped {
			fmt.Printf("%s skipped: %s\n", s.Phase, s.Reason)
			continue
		}
		fmt.Println(s.Phase)
	}
	// Output:
	// 200 OK
	// DNS skipped: IP address, no lookup
	// TCP
	// TTFB
	// Download
}
