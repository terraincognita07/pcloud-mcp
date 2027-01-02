package pcloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// silentAfter sends prefix and then nothing until the client goes away.
func silentAfter(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if prefix != "" {
			io.WriteString(w, prefix)
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	}
}

func TestSilentServerIsGivenUp(t *testing.T) {
	for _, prefix := range []string{"", `{"result":`} {
		c := newTestClient(t, silentAfter(prefix))
		c.readStall, c.changeStall = 50*time.Millisecond, 50*time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if _, err := c.GetUserInfo(ctx); !errors.Is(err, ErrStalled) || errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("read, sent %q: %v; want ErrStalled only", prefix, err)
		}
		if err := c.DeleteFile(ctx, 1); !errors.Is(err, ErrStalled) || !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("change, sent %q: %v; want ErrStalled with an unknown outcome", prefix, err)
		}
		if _, err := c.Download(ctx, c.scheme+"://"+c.host+"/x", io.Discard); !errors.Is(err, ErrStalled) {
			t.Errorf("download, sent %q: %v; want ErrStalled", prefix, err)
		}
	}
}

// TestChangesGetTheLongerLimit: pCloud may work on a big copy before answering.
func TestChangesGetTheLongerLimit(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, `{"result":0,"metadata":{"name":"f","fileid":1}}`)
	})
	c.readStall, c.changeStall = 20*time.Millisecond, 10*time.Second
	if _, err := c.CopyFile(context.Background(), 1, 2, ""); err != nil {
		t.Errorf("slow change was cut off: %v", err)
	}
	if _, err := c.GetUserInfo(context.Background()); !errors.Is(err, ErrStalled) {
		t.Errorf("slow read: %v; want ErrStalled", err)
	}
}

// TestSlowTransferIsNotCutOff: bytes keep moving for several times the limit.
func TestSlowTransferIsNotCutOff(t *testing.T) {
	const limit, step, steps = 400 * time.Millisecond, 50 * time.Millisecond, 24
	t.Run("download", func(t *testing.T) {
		t.Parallel()
		c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			for range steps {
				io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				time.Sleep(step)
			}
		})
		c.readStall = limit
		if n, err := c.Download(context.Background(), c.scheme+"://"+c.host+"/x", io.Discard); err != nil || n != steps {
			t.Errorf("n = %d, err = %v; want all %d bytes", n, err, steps)
		}
	})
	t.Run("upload", func(t *testing.T) {
		t.Parallel()
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{"result":0,"metadata":[{"name":"f","fileid":1}]}`)
		})
		c.changeStall = limit
		if _, err := c.UploadFile(context.Background(), 1, "f", &slowReader{steps, step}, -1); err != nil {
			t.Errorf("slow upload was cut off: %v", err)
		}
	})
}

type slowReader struct {
	left int
	step time.Duration
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.step)
	r.left--
	return copy(p, "x"), nil
}

// TestCallerCancelIsNotAStall keeps the two reasons apart.
func TestCallerCancelIsNotAStall(t *testing.T) {
	c := newTestClient(t, silentAfter(""))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.GetUserInfo(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), ErrStalled.Error()) {
		t.Errorf("err = %v; want the caller's deadline", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOAuthExchangeHasDeadline(t *testing.T) {
	refused := errors.New("stop here")
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if at, ok := r.Context().Deadline(); !ok || time.Until(at) > oauthTimeout {
			t.Errorf("deadline = %v (set=%v); want within %v", at, ok, oauthTimeout)
		}
		return nil, refused
	})}
	if _, err := ExchangeOAuthCode(context.Background(), hc, "api.pcloud.com", "id", "secret", "code"); !errors.Is(err, refused) {
		t.Errorf("err = %v; want the transport's error", err)
	}
}

// TestDownload_ClientHangsUp: the MCP SDK cancels a call with io.EOF as the cause
// when the client disconnects. That must not pass for the end of the file.
func TestDownload_ClientHangsUp(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write(make([]byte, 100))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancelCause(context.Background())
	n, err := c.Download(ctx, c.scheme+"://"+c.host+"/f", writerFunc(func(p []byte) (int, error) {
		cancel(io.EOF) // the first bytes are here, the rest never comes
		return len(p), nil
	}))
	if n != 100 || !errors.Is(err, context.Canceled) {
		t.Errorf("n = %d, err = %v; want 100 and context.Canceled", n, err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
