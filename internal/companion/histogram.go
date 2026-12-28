package companion

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

const latencyBucketCount = 12

// latencyBucketsSeconds are the upper bounds (seconds) of the delivery/sync latency histograms.
var latencyBucketsSeconds = [latencyBucketCount]float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30,
}

// latencyHistogram is a lock-free Prometheus histogram (cumulative buckets, sum in microseconds,
// count) safe for concurrent delivery workers.
type latencyHistogram struct {
	buckets   [latencyBucketCount]atomic.Int64
	sumMicros atomic.Int64
	count     atomic.Int64
}

// Observe records one latency sample.
func (h *latencyHistogram) Observe(elapsed time.Duration) {
	if elapsed < 0 {
		elapsed = 0
	}
	seconds := elapsed.Seconds()
	for i, bound := range latencyBucketsSeconds {
		if seconds <= bound {
			h.buckets[i].Add(1)
		}
	}
	h.sumMicros.Add(elapsed.Microseconds())
	h.count.Add(1)
}

// render writes the histogram in Prometheus text exposition format.
func (h *latencyHistogram) render(out *strings.Builder, name, help string) {
	fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	for i, bound := range latencyBucketsSeconds {
		fmt.Fprintf(out, "%s_bucket{le=\"%g\"} %d\n", name, bound, h.buckets[i].Load())
	}
	count := h.count.Load()
	fmt.Fprintf(out, "%s_bucket{le=\"+Inf\"} %d\n", name, count)
	fmt.Fprintf(out, "%s_sum %g\n", name, float64(h.sumMicros.Load())/1e6)
	fmt.Fprintf(out, "%s_count %d\n", name, count)
}
