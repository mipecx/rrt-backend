package ws

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func startHub(t *testing.T) (*Hub, string) {
	t.Helper()
	hub := NewHub([]string{"http://allowed.test"})
	go hub.Run()
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	t.Cleanup(srv.Close)
	return hub, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func (h *Hub) clientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func waitForClients(t *testing.T, h *Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.clientCount() != n {
		if time.Now().After(deadline) {
			t.Fatalf("hub has %d clients, want %d", h.clientCount(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func dial(t *testing.T, url, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	if origin != "" {
		header.Set("Origin", origin)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(url, header)
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	return conn, resp, err
}

func TestHub_BroadcastReachesAllClients(t *testing.T) {
	hub, url := startHub(t)
	a, _, err := dial(t, url, "http://allowed.test")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := dial(t, url, "") // non-browser clients (mobile app) send no Origin
	if err != nil {
		t.Fatal(err)
	}
	waitForClients(t, hub, 2)

	hub.Broadcast([]byte(`{"type":"INCIDENT_UPDATE"}`))

	for name, c := range map[string]*websocket.Conn{"a": a, "b": b} {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, msg, err := c.ReadMessage()
		if err != nil || string(msg) != `{"type":"INCIDENT_UPDATE"}` {
			t.Errorf("client %s got %q, %v", name, msg, err)
		}
	}
}

func TestHub_RejectsUnknownOrigin(t *testing.T) {
	hub, url := startHub(t)
	_, resp, err := dial(t, url, "http://evil.test")
	if err == nil {
		t.Fatal("connection from a foreign origin was accepted")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("response = %v, want 403", resp)
	}
	if hub.clientCount() != 0 {
		t.Error("rejected client was registered")
	}
}

func TestHub_DropsDisconnectedClients(t *testing.T) {
	hub, url := startHub(t)
	c, _, err := dial(t, url, "")
	if err != nil {
		t.Fatal(err)
	}
	waitForClients(t, hub, 1)
	_ = c.Close()

	// The hub notices a dead client on the next write; a few broadcasts make sure
	// the closed socket's buffers fill and the write fails.
	deadline := time.Now().Add(2 * time.Second)
	for hub.clientCount() != 0 && time.Now().Before(deadline) {
		hub.Broadcast([]byte("ping"))
		time.Sleep(10 * time.Millisecond)
	}
	if hub.clientCount() != 0 {
		t.Error("closed client is still registered after broadcasts")
	}
}
