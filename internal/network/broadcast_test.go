package network

import (
	"strings"
	"testing"
)

func TestSecureTCPTransportBroadcastReturnsErrorOnUnreachablePeer(t *testing.T) {
	tr := &SecureTCPTransport{
		peers: map[string]string{
			"bad\nid\tpeer": "127.0.0.1:1",
		},
		connectionErrors: map[string]int{},
	}
	err := tr.Broadcast("test", []byte("hello"))
	if err == nil {
		t.Fatal("expected broadcast error for unreachable peer, got nil")
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "\n\r\t") {
		t.Errorf("expected control chars sanitized in error message, got %q", msg)
	}
	if !strings.Contains(msg, "bad_id_peer") {
		t.Errorf("expected sanitized peer id in error message, got %q", msg)
	}
}
