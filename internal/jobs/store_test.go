package jobs

import (
	"errors"
	"strings"
	"testing"
)

func newStore(t *testing.T, limit int64) (*blobStore, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := openBlobStore(dir, limit)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func expectUsage(t *testing.T, s *blobStore, stored, pending int64) {
	t.Helper()
	if gotStored, gotPending := s.usage(); gotStored != stored || gotPending != pending {
		t.Errorf("usage: stored %d, pending %d; want %d, %d", gotStored, gotPending, stored, pending)
	}
}

func TestBlobStorePut(t *testing.T) {
	s, dir := newStore(t, 10)
	name, n, err := s.put(strings.NewReader("abcd"), 5)
	if err != nil || n != 4 {
		t.Fatalf("put: %d bytes, %v", n, err)
	}
	expectUsage(t, s, 4, 0)

	// Too large for maxBytes, and too large for the store: nothing remains.
	if _, _, err := s.put(strings.NewReader("123456"), 5); !errors.Is(err, ErrTooLarge) {
		t.Errorf("6 bytes with maxBytes 5: %v", err)
	}
	if _, _, err := s.put(strings.NewReader("1234567"), 100); !errors.Is(err, ErrBusy) {
		t.Errorf("7 bytes with 6 free: %v", err)
	}
	expectUsage(t, s, 4, 0)
	if n := countFiles(t, dir); n != 1 {
		t.Errorf("%d blobs, want 1", n)
	}

	s.remove(name, 4)
	s.remove("", 99) // no blob: nothing changes
	expectUsage(t, s, 0, 0)
}

func TestBlobStoreReservation(t *testing.T) {
	s, dir := newStore(t, 10)
	if _, ok := s.reserve(11); ok {
		t.Fatal("reserved more than the limit")
	}
	res, ok := s.reserve(8)
	if !ok {
		t.Fatal("reserve 8 of 10 failed")
	}
	expectUsage(t, s, 0, 8)
	if s.fits(3) || !s.fits(2) {
		t.Error("fits ignores the reservation")
	}

	blob, err := res.put(strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatal(err)
	}
	expectUsage(t, s, 3, 5)
	// A short source and a write beyond the reservation fail and change
	// nothing.
	if _, err := res.put(strings.NewReader("ab"), 3); !errors.Is(err, ErrInvalidResult) {
		t.Errorf("short source: %v", err)
	}
	if _, err := res.put(strings.NewReader("123456"), 6); !errors.Is(err, ErrInvalidResult) {
		t.Errorf("beyond the reservation: %v", err)
	}
	expectUsage(t, s, 3, 5)

	res.release()
	expectUsage(t, s, 3, 0)
	s.remove(blob, 3)
	expectUsage(t, s, 0, 0)
	if n := countFiles(t, dir); n != 0 {
		t.Errorf("%d blobs left", n)
	}
}
