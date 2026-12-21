package sse

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// serializedWriter 模拟 net/http 的 ResponseWriter：并发写入会直接 panic，
// 与真实 net/http 的行为一致（并发 Write/Flush 会破坏内部状态并崩溃）。
type serializedWriter struct {
	inFlight int32
	writes   int32
}

func (w *serializedWriter) Header() http.Header { return http.Header{} }
func (w *serializedWriter) WriteHeader(int)     {}
func (w *serializedWriter) Flush()              {}
func (w *serializedWriter) Write(p []byte) (int, error) {
	if atomic.AddInt32(&w.inFlight, 1) != 1 {
		atomic.AddInt32(&w.inFlight, -1)
		panic("concurrent write to ResponseWriter")
	}
	// 放大写入窗口，确保并发写入会被检测到
	time.Sleep(50 * time.Microsecond)
	atomic.AddInt32(&w.writes, 1)
	atomic.AddInt32(&w.inFlight, -1)
	return len(p), nil
}

func TestClientSendSerialized(t *testing.T) {
	w := &serializedWriter{}
	c := &Client{ID: "c1", Writer: w}

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if err := c.Send([]byte(`{"type":"log","logs":"line"}`)); err != nil {
					t.Errorf("Send failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt32(&w.writes); got != 600 {
		t.Fatalf("writes = %d, want 600", got)
	}
}

func TestClientCloseStopsSends(t *testing.T) {
	w := &serializedWriter{}
	c := &Client{ID: "c1", Writer: w}

	c.Close()

	if err := c.Send([]byte("x")); err == nil {
		t.Fatal("Send after Close should return an error")
	}
	if got := atomic.LoadInt32(&w.writes); got != 0 {
		t.Fatalf("writes after Close = %d, want 0", got)
	}
}
