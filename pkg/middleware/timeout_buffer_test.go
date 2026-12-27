package middleware_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/middleware"
)

// pattern returns n bytes whose order shows in a comparison.
func pattern(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i ^ i>>8 ^ i>>16)
	}
	return p
}

// writeSizes answers with data split into writes of the given sizes, the
// last one repeated. It reuses one buffer, as io.Copy does.
func writeSizes(data []byte, sizes ...int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var buf []byte
		for i, rest := 0, data; len(rest) > 0; i++ {
			n := min(sizes[min(i, len(sizes)-1)], len(rest))
			buf = append(buf[:0], rest[:n]...)
			if wrote, err := w.Write(buf); wrote != n || err != nil {
				panic("short write to the buffer")
			}
			clear(buf)
			rest = rest[n:]
		}
	})
}

// However a handler splits its writes, the client reads the same response.
func TestTimeoutKeepsTheBodyHoweverItIsWritten(t *testing.T) {
	const kib = 1 << 10
	for name, tc := range map[string]struct {
		size   int
		writes []int
	}{
		"nothing":                    {0, []int{1}},
		"small pieces":               {2000, []int{7}},
		"one large write":            {300 * kib, []int{300 * kib}},
		"io.Copy pieces":             {300 * kib, []int{32 * kib}},
		"small pieces, large body":   {300 * kib, []int{999}},
		"small, then large":          {300 * kib, []int{3, 200 * kib, 5}},
		"large, then small":          {300 * kib, []int{100*kib + 1, 11}},
		"a byte around the boundary": {100 * kib, []int{32*kib - 1, 1, 1, 32*kib + 1}},
	} {
		t.Run(name, func(t *testing.T) {
			data := pattern(tc.size)
			srv := httptest.NewServer(middleware.Timeout(10 * time.Second)(writeSizes(data, tc.writes...)))
			defer srv.Close()
			resp, body, _ := get(t, srv.URL)
			if resp.StatusCode != http.StatusOK || body != string(data) {
				t.Errorf("got %d with %d bytes, equal to what was written: %t; want 200 with %d",
					resp.StatusCode, len(body), body == string(data), len(data))
			}
		})
	}
}

// failingWriter is a client that went away: every write fails.
type failingWriter struct {
	*httptest.ResponseRecorder
	writes [][]byte
}

func (w *failingWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, bytes.Clone(p))
	return 0, errors.New("broken pipe")
}

// The writer behind Timeout picks the content type from its first write, so
// a short first write must arrive together with what follows; and once a
// write fails, the rest of the body is not attempted.
func TestTimeoutFirstWriteCarriesEnoughToSniffAndAFailureStopsTheRest(t *testing.T) {
	data := pattern(300 << 10)
	w := &failingWriter{ResponseRecorder: httptest.NewRecorder()}
	middleware.Timeout(10*time.Second)(writeSizes(data, 3, 32<<10)).
		ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if len(w.writes) != 1 {
		t.Fatalf("writes = %d, want 1: the first one failed", len(w.writes))
	}
	if first := w.writes[0]; len(first) < 512 || !bytes.HasPrefix(data, first) {
		t.Errorf("first write has %d bytes, want at least the 512 that net/http sniffs, from the start of the body", len(first))
	}
}

// Buffering a body written in pieces costs about its size, not the several
// times it that growing one slice does.
func TestTimeoutBuffersPiecesWithoutCopyingTheBodyAgain(t *testing.T) {
	const size = 4 << 20
	piece := make([]byte, 32<<10)
	h := middleware.Timeout(10 * time.Second)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range size / len(piece) {
			_, _ = w.Write(piece)
		}
	}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := &failingWriter{ResponseRecorder: httptest.NewRecorder()}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	h.ServeHTTP(w, r)
	runtime.ReadMemStats(&after)
	// Half as much again leaves room for the recorder's copy of one write
	// and for whatever else the process allocates meanwhile.
	if got := after.TotalAlloc - before.TotalAlloc; got > size*3/2 {
		t.Errorf("allocated %d bytes for a body of %d, want at most %d", got, size, size*3/2)
	}
}
