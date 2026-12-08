package captcha

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom/domtest"
)

func TestStaleGenerationCommandsAreRejectedAfterRebind(t *testing.T) {
	b := NewBridge()
	b.Bind(domtest.NewFakePage("https://a.example/"))
	gen, ctx := b.Binding()
	ran := false
	result := make(chan error, 1)
	go func() {
		_, err := b.CallBound(ctx, gen, func(dom.Page) (any, error) { ran = true; return nil, nil }, 5*time.Second)
		result <- err
	}()
	// Wait until the command is queued, then a new session binds before it is served.
	time.Sleep(50 * time.Millisecond)
	b.Bind(domtest.NewFakePage("https://b.example/"))
	if !b.Stale(gen) {
		t.Fatal("old generation not stale after Bind")
	}
	b.Commands().Serve(0)
	err := <-result
	if ran || (!errors.Is(err, ErrStaleBind) && !errors.Is(err, context.Canceled)) {
		t.Fatalf("stale command ran=%v err=%v", ran, err)
	}
	if b.Cancelled.IsSet() {
		t.Fatal("Bind must clear Cancelled for the new generation")
	}
}

func TestUnparseableSolverProxyFailsInsteadOfGoingDirect(t *testing.T) {
	c := NewVisionClient("https://api.example.com/v1", "k", "m", "openai", "::not a url")
	if _, err := c.SelectTiles(context.Background(), Challenge{Prompt: "p"}); err == nil || err.Error() != "invalid solver proxy URL" {
		t.Fatalf("want invalid proxy error, got %v", err)
	}
	a, _ := transportFor("")
	b, _ := transportFor("")
	if a != b {
		t.Fatal("transport not shared")
	}
}

func TestCancelAbortsTheInFlightVisionRequest(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := NewVisionClient(srv.URL+"/v1", "k", "m", "openai", "")
	b := NewBridge()
	b.Bind(domtest.NewFakePage(""))
	_, ctx := b.Binding()
	done := make(chan error, 1)
	go func() {
		_, err := c.SelectTiles(ctx, Challenge{Prompt: "p", Tiles: [][]byte{[]byte("x")}})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	b.Cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled request succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not abort the Vision request")
	}
}
