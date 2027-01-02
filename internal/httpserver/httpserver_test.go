package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// okHandler is a stand-in for the wrapped MCP handler; reaching it means auth
// passed.
var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	io.WriteString(w, "reached")
})

func do(t *testing.T, h http.Handler, authHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBearerAuth_AcceptsCorrectToken(t *testing.T) {
	h := BearerAuth("s3cret", okHandler, slog.New(slog.DiscardHandler))
	rec := do(t, h, "Bearer s3cret")
	if rec.Code != http.StatusOK || rec.Body.String() != "reached" {
		t.Errorf("correct token: code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestBearerAuth_AcceptsCaseInsensitiveScheme(t *testing.T) {
	h := BearerAuth("s3cret", okHandler, slog.New(slog.DiscardHandler))
	if rec := do(t, h, "bearer s3cret"); rec.Code != http.StatusOK {
		t.Errorf("lowercase scheme rejected: %d", rec.Code)
	}
}

// Note: BearerAuth compares with subtle.ConstantTimeCompare. The constant-time
// *timing* property is deliberately not unit-tested — a timing assertion is
// inherently flaky and non-portable; we pin the behavioral contract (reject
// wrong/prefix/missing, accept correct) instead.
func TestBearerAuth_RejectsWrongMissingMalformed(t *testing.T) {
	h := BearerAuth("s3cret", okHandler, slog.New(slog.DiscardHandler))
	cases := map[string]string{
		"wrong token":   "Bearer nope",
		"no header":     "",
		"no scheme":     "s3cret",
		"wrong scheme":  "Basic s3cret",
		"empty bearer":  "Bearer ",
		"prefix of tok": "Bearer s3cre",
	}
	for name, hdr := range cases {
		rec := do(t, h, hdr)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: code=%d; want 401", name, rec.Code)
		}
		if rec.Body.String() == "reached" {
			t.Errorf("%s: handler was reached despite bad auth", name)
		}
	}
}

func TestBearerAuth_Sets401Challenge(t *testing.T) {
	h := BearerAuth("s3cret", okHandler, slog.New(slog.DiscardHandler))
	rec := do(t, h, "")
	if got := rec.Header().Get("WWW-Authenticate"); got == "" {
		t.Error("401 should carry a WWW-Authenticate challenge header")
	}
}

func TestServe_RefusesEmptyToken(t *testing.T) {
	err := Serve(context.Background(), "127.0.0.1:0", "", okHandler, nil)
	if err == nil {
		t.Fatal("Serve must refuse to start without a token")
	}
}

func TestServe_RefusesWhitespaceToken(t *testing.T) {
	if err := Serve(context.Background(), "127.0.0.1:0", "   ", okHandler, nil); err == nil {
		t.Error("Serve must refuse a whitespace-only token")
	}
}

// TestServe_RefusesShortToken guards the MinTokenLength floor: a too-short
// (trivially brute-forceable) secret must not be served to the network.
func TestServe_RefusesShortToken(t *testing.T) {
	short := "abc123"
	if len(short) >= MinTokenLength {
		t.Fatalf("test token unexpectedly long enough: %d", len(short))
	}
	if err := Serve(context.Background(), "127.0.0.1:0", short, okHandler, nil); err == nil {
		t.Error("Serve must refuse a token shorter than MinTokenLength")
	}
}

// validToken meets MinTokenLength for tests that need Serve to actually start.
const validToken = "0123456789abcdef0123" // 20 chars

// TestServe_FinishesStartedRequest: on cancellation the server stops accepting,
// but a request already being handled gets its answer before Serve returns.
func TestServe_FinishesStartedRequest(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	started, release := make(chan struct{}), make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, addr, validToken, slow, nil) }()

	answer := make(chan string, 1)
	go func() {
		for range 200 { // until the listener is up
			req, _ := http.NewRequest(http.MethodGet, "http://"+addr, nil)
			req.Header.Set("Authorization", "Bearer "+validToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				select {
				case <-started:
					answer <- err.Error()
					return
				case <-time.After(10 * time.Millisecond):
					continue
				}
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			answer <- string(body)
			return
		}
		answer <- "the server never came up"
	}()

	select {
	case <-started:
	case got := <-answer:
		t.Fatal(got)
	}
	cancel()
	refused := false
	for deadline := time.Now().Add(3 * time.Second); !refused && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		c, err := net.Dial("tcp", addr)
		if refused = err != nil; !refused {
			c.Close()
		}
	}
	if !refused {
		t.Error("still accepting connections after cancellation")
	}
	select {
	case err := <-served:
		t.Errorf("Serve returned (%v) while a request was being handled", err)
	default:
	}
	close(release)
	if got := <-answer; got != "finished" {
		t.Errorf("started request got %q; want its answer", got)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestBearerToken(t *testing.T) {
	cases := map[string]string{
		"Bearer abc":   "abc",
		"bearer abc":   "abc",
		"BEARER abc":   "abc",
		"Bearer  abc ": "abc",
		"Basic abc":    "",
		"abc":          "",
		"":             "",
		"Bearer":       "",
		"Bearer ":      "",
	}
	for in, want := range cases {
		if got := bearerToken(in); got != want {
			t.Errorf("bearerToken(%q) = %q; want %q", in, got, want)
		}
	}
}

// TestLimitsAreSane: a limit that is far off is as good as none, or breaks honest
// clients. The ranges leave room for tuning.
func TestLimitsAreSane(t *testing.T) {
	srv := newServer("127.0.0.1:0", validToken, okHandler, slog.New(slog.DiscardHandler))
	for name, l := range map[string]struct{ got, min, max time.Duration }{
		"headers":          {srv.ReadHeaderTimeout, time.Second, 30 * time.Second},
		"idle connections": {srv.IdleTimeout, 30 * time.Second, 10 * time.Minute},
		"refusal log":      {refusalInterval, 30 * time.Second, time.Hour},
		"shutdown":         {shutdownGrace, time.Second, 9 * time.Second}, // Docker kills after 10
	} {
		if l.got < l.min || l.got > l.max {
			t.Errorf("%s: %v; want between %v and %v", name, l.got, l.min, l.max)
		}
	}
}

// TestRefusedConnectionIsClosed: without the token nobody may keep a connection,
// neither by waiting after the answer nor by never finishing the body.
func TestRefusedConnectionIsClosed(t *testing.T) {
	ts := httptest.NewServer(BearerAuth(validToken, okHandler, slog.New(slog.DiscardHandler)))
	t.Cleanup(ts.Close) // after the parallel subtests
	for name, request := range map[string]string{
		"idle":             "GET / HTTP/1.1\r\nHost: x\r\n\r\n",
		"body never ends":  "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nabc",
		"chunks never end": "POST / HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, err := net.Dial("tcp", ts.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, request); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			answer, err := io.ReadAll(conn) // ends when the server closes
			if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 401 ") {
				t.Errorf("answer = %q, err = %v; want 401 and a closed connection", answer, err)
			}
		})
	}
}

// TestRefusalsAreLogged: the owner can see that somebody is refused and why, in
// few lines and without waiting for the next refusal.
func TestRefusalsAreLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out strings.Builder
		l := &refusalLog{logger: slog.New(slog.NewTextHandler(&out, nil)), every: time.Minute}
		expect := func(when, want string) {
			t.Helper()
			synctest.Wait()
			l.mu.Lock() // the timer writes under it
			got := out.String()
			out.Reset()
			l.mu.Unlock()
			if want == "" && got != "" || want != "" && (strings.Count(got, "\n") != 1 || !strings.Contains(got, want)) {
				t.Errorf("%s: log = %q; want %q", when, got, want)
			}
		}
		l.add(true)
		expect("first refusal", "without_token=1 wrong_token=0")
		l.add(true)
		for range 500 {
			l.add(false)
		}
		expect("burst", "")
		time.Sleep(time.Minute)
		expect("a minute later", "without_token=1 wrong_token=500")
		l.add(false)
		expect("still within the next minute", "")
		time.Sleep(time.Minute)
		expect("end of that minute", "without_token=0 wrong_token=1")
		time.Sleep(time.Hour)
		expect("nothing refused", "")
		l.add(true)
		expect("after a quiet time", "without_token=1 wrong_token=0")
		time.Sleep(time.Minute) // let the last timer end
	})
}

// TestRefusalLogHasNoToken goes through the handler.
func TestRefusalLogHasNoToken(t *testing.T) {
	var out strings.Builder
	h := BearerAuth("s3cret", okHandler, slog.New(slog.NewTextHandler(&out, nil)))
	do(t, h, "Bearer s3cret")
	if out.String() != "" {
		t.Errorf("an accepted request was logged as refused: %q", out.String())
	}
	do(t, h, "Bearer almost-the-secret")
	if got := out.String(); !strings.Contains(got, "wrong_token=1") || strings.Contains(got, "almost") {
		t.Errorf("log = %q; want the refusal without the token", got)
	}
}

// TestServe_OpenStreamDoesNotFailShutdown: a connected client holds a stream
// that never ends by itself.
func TestServe_OpenStreamDoesNotFailShutdown(t *testing.T) {
	old := shutdownGrace
	shutdownGrace = 50 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = old })

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	open := make(chan struct{})
	stream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		close(open)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, addr, validToken, stream, nil) }()

	var resp *http.Response
	for range 200 {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr, nil)
		req.Header.Set("Authorization", "Bearer "+validToken)
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-open
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v; want a clean end", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve is still running")
	}
}
