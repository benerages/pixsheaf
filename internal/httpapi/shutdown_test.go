package httpapi

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"testing/fstest"
	"time"
)

// An open event stream ends only with its job, so without a signal it would
// hold up the shutdown until the timeout.
func TestShutdownEndsEventStreams(t *testing.T) {
	e := newAPI(t, Options{})
	jc, resp := e.create(t, emptyPipeline, 2)
	expect(t, resp, http.StatusCreated, "")

	srv := New("", fstest.MapFS{}, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{Jobs: e.m})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	req, err := http.NewRequest("GET", "http://"+ln.Addr().String()+"/api/v1/jobs/"+jc.Job.Id+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+jc.Token)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	body := bufio.NewReader(stream.Body)
	if line, err := body.ReadString('\n'); err != nil || line != "event: job\n" {
		t.Fatalf("first line %q, %v", line, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with an open event stream: %v", err)
	}
	// The stream ends cleanly, not with a broken connection.
	if _, err := io.Copy(io.Discard, body); err != nil {
		t.Errorf("end of the stream: %v", err)
	}
	// A second call must not panic.
	_ = srv.Shutdown(ctx)
}
