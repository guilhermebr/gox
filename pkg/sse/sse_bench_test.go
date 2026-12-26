package sse

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime/metrics"
	"strconv"
	"sync"
	"testing"
	"time"
)

// The streams are served in process to a writer that discards them: the
// benchmarks measure the hub, not the network. docs/benchmarks.md says how
// to run and compare them.

const benchData = `{"id":"ord_42","status":"paid","total_cents":1250,"currency":"BRL"}`

// benchSelectors are the shapes of subscription the publish benchmarks use:
// each returns the topic parameters of a subscriber, which match
// /orders/42 only if it is interested.
var benchSelectors = []struct {
	name   string
	topics func(interested bool) []string
}{
	{"exact", func(interested bool) []string {
		if interested {
			return []string{"/orders/42"}
		}
		return []string{"/orders/43"}
	}},
	{"template", func(interested bool) []string {
		if interested {
			return []string{"/orders/{id}"}
		}
		return []string{"/users/{id}"}
	}},
	// The default MaxTopics, with the match last: the most work one
	// subscription can ask of the hub.
	{"32exact", func(interested bool) []string {
		topics := make([]string, 32)
		for i := range topics {
			topics[i] = "/orders/" + strconv.Itoa(100+i)
		}
		if interested {
			topics[len(topics)-1] = "/orders/42"
		}
		return topics
	}},
}

func benchHub(b *testing.B) *Hub {
	b.Helper()
	// No heartbeat or age limit fires during a run.
	h, err := New(Config{Heartbeat: time.Hour, MaxAge: -1}, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	return h
}

func benchSubscriber(b *testing.B, h *Hub, topics ...string) *subscriber {
	b.Helper()
	s := &subscriber{ch: make(chan Update, h.cfg.Buffer)}
	for _, t := range topics {
		sel, err := parseSelector(t)
		if err != nil {
			b.Fatal(err)
		}
		s.selectors = append(s.selectors, sel)
	}
	return s
}

func benchPublish(b *testing.B, h *Hub, topic string) string {
	b.Helper()
	id, err := h.Publish(context.Background(), Update{Topics: []string{topic}, Event: "order.paid", Data: benchData})
	if err != nil {
		b.Fatal(err)
	}
	return id
}

// BenchmarkPublish is what one Publish costs its caller: matching every
// subscriber and queueing the update for the interested ones, all under the
// hub's lock. The queues are emptied off the clock before they fill.
func BenchmarkPublish(b *testing.B) {
	for _, subs := range []int{100, 1000, 10000} {
		for _, sel := range benchSelectors {
			for _, percent := range []int{1, 10, 100} {
				b.Run(fmt.Sprintf("subs=%d/selector=%s/interested=%d%%", subs, sel.name, percent), func(b *testing.B) {
					h := benchHub(b)
					var interested []*subscriber
					for i := range subs {
						match := i%100 < percent
						s := benchSubscriber(b, h, sel.topics(match)...)
						if _, err := h.subscribe(s, ""); err != nil {
							b.Fatal(err)
						}
						if match {
							interested = append(interested, s)
						}
					}
					queued := 0
					b.ReportAllocs()
					for b.Loop() {
						if queued == h.cfg.Buffer {
							b.StopTimer()
							for _, s := range interested {
								for range queued {
									<-s.ch
								}
							}
							queued = 0
							b.StartTimer()
						}
						benchPublish(b, h, "/orders/42")
						queued++
					}
					if len(h.subs) != subs {
						b.Fatalf("%d subscribers left of %d: a queue overflowed", len(h.subs), subs)
					}
					for _, s := range interested {
						if len(s.ch) != queued {
							b.Fatalf("an interested subscriber has %d updates queued, want %d", len(s.ch), queued)
						}
					}
				})
			}
		}
	}
}

// benchStream is the ResponseWriter of one stream. It calls wrote after
// each event or comment, which the hub sends in a single Write.
type benchStream struct {
	h     http.Header
	wrote func()
}

func (w *benchStream) Header() http.Header { return w.h }

func (w *benchStream) WriteHeader(int) {}

func (w *benchStream) Write(p []byte) (int, error) {
	w.wrote()
	return len(p), nil
}

func (w *benchStream) Flush() {}

func (w *benchStream) SetReadDeadline(time.Time) error { return nil }

func (w *benchStream) SetWriteDeadline(time.Time) error { return nil }

func benchStreamRequest(ctx context.Context, topic, lastID string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/events?"+url.Values{"topic": {topic}}.Encode(), nil)
	if lastID != "" {
		r.Header.Set("Last-Event-ID", lastID)
	}
	return r.WithContext(ctx)
}

// BenchmarkDeliver is the time from Publish until every open stream has
// written the update: it adds waking a goroutine per stream and encoding the
// event for each to what BenchmarkPublish measures.
func BenchmarkDeliver(b *testing.B) {
	for _, subs := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("subs=%d", subs), func(b *testing.B) {
			h := benchHub(b)
			ctx, cancel := context.WithCancel(context.Background())
			var pending, streams sync.WaitGroup
			pending.Add(subs) // the comment that opens each stream
			for range subs {
				streams.Go(func() {
					h.ServeHTTP(&benchStream{h: make(http.Header), wrote: pending.Done}, benchStreamRequest(ctx, "/orders/42", ""))
				})
			}
			pending.Wait()
			b.ReportAllocs()
			for b.Loop() {
				pending.Add(subs)
				benchPublish(b, h, "/orders/42")
				pending.Wait()
			}
			cancel()
			streams.Wait()
		})
	}
}

// benchFullHistory fills the history (1,000 updates by default) with 100
// topics in turn, /orders/0 to /orders/99, and returns the IDs, oldest first.
func benchFullHistory(b *testing.B, h *Hub) []string {
	b.Helper()
	// Publish past the end so the ring has wrapped.
	ids := make([]string, h.cfg.History+h.cfg.History/2)
	for i := range ids {
		ids[i] = benchPublish(b, h, "/orders/"+strconv.Itoa(i%100))
	}
	return ids[len(ids)-h.cfg.History:]
}

// BenchmarkReplay is one reconnect against a full history: finding
// Last-Event-ID and collecting what the client missed, under the hub's lock.
func BenchmarkReplay(b *testing.B) {
	h := benchHub(b)
	ids := benchFullHistory(b, h)
	last := len(ids) - 1
	positions := []struct {
		name, id     string
		all, oneType int // updates replayed to each selector
	}{
		{"missed=0", ids[last], 0, 0},
		{"missed=100", ids[last-100], 100, 1},
		{"missed=999", ids[0], 999, 10},
		{"missed=unknown", "gone", 1, 1}, // the ResyncEvent
	}
	for _, p := range positions {
		for _, sel := range []struct {
			name, topic string
			want        int
		}{
			{"all", "*", p.all},
			{"1%", "/orders/99", p.oneType},
		} {
			b.Run(p.name+"/interested="+sel.name, func(b *testing.B) {
				s := benchSubscriber(b, h, sel.topic)
				b.ReportAllocs()
				for b.Loop() {
					missed, err := h.subscribe(s, p.id)
					if err != nil || len(missed) != sel.want {
						b.Fatalf("subscribe = %d updates, %v; want %d", len(missed), err, sel.want)
					}
					h.unsubscribe(s)
				}
			})
		}
	}
}

// BenchmarkReconnect is a wave of clients reconnecting at once, as after a
// deploy of the proxy in front: the time until every one has its replay from
// a full history. lock-wait-ns/op adds up the time all of them spent waiting
// for the hub's lock (runtime/metrics /sync/mutex/wait/total:seconds).
func BenchmarkReconnect(b *testing.B) {
	for _, clients := range []int{100, 1000} {
		for _, missed := range []int{10, 999} {
			b.Run(fmt.Sprintf("clients=%d/missed=%d", clients, missed), func(b *testing.B) {
				h := benchHub(b)
				ids := benchFullHistory(b, h)
				lastID := ids[len(ids)-1-missed]
				b.ReportAllocs()
				before := lockWait()
				for b.Loop() {
					var streams sync.WaitGroup
					for range clients {
						streams.Go(func() {
							ctx, cancel := context.WithCancel(context.Background())
							defer cancel()
							left := 1 + missed // the opening comment, then the replay
							h.ServeHTTP(&benchStream{h: make(http.Header), wrote: func() {
								if left--; left == 0 {
									cancel() // the client has everything: hang up
								}
							}}, benchStreamRequest(ctx, "*", lastID))
							if left != 0 {
								b.Errorf("stream ended with %d writes left", left)
							}
						})
					}
					streams.Wait()
				}
				b.ReportMetric(float64((lockWait()-before).Nanoseconds())/float64(b.N), "lock-wait-ns/op")
			})
		}
	}
}

// lockWait returns the time goroutines have spent blocked on mutexes since
// the process started.
func lockWait() time.Duration {
	s := []metrics.Sample{{Name: "/sync/mutex/wait/total:seconds"}}
	metrics.Read(s)
	return time.Duration(s[0].Value.Float64() * float64(time.Second))
}
