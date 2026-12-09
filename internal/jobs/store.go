package jobs

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"
)

// blobStore keeps uploads and results as files ("blobs") with random names
// in one directory, and counts their bytes against a limit so that a full
// tmpfs shows up as ErrBusy instead of a failed write. It is the only
// place that changes the byte counts:
//
//   - put stores an upload whose length is unknown; its bytes are counted
//     as they arrive.
//   - reserve sets bytes aside for a worker's result of known length;
//     reservation.put moves them to the stored bytes blob by blob, and
//     reservation.release returns what is left.
//   - remove deletes a blob and stops counting it.
//
// It has its own lock; the Manager may call it while holding m.mu, never
// the other way round.
type blobStore struct {
	// root confines every file operation to the directory, so that no blob
	// name can reach a file outside it.
	root  *os.Root
	limit int64

	mu sync.Mutex
	// stored counts the bytes of all blobs; pending the bytes reserved or
	// being received for blobs not finished yet.
	stored  int64
	pending int64
}

// openBlobStore opens dir (created with mode 0700 if needed) and empties
// it: it is a tmpfs directory that only this process uses.
func openBlobStore(dir string, limit int64) (*blobStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	s := &blobStore{root: root, limit: limit}
	if err := s.clear(); err != nil {
		_ = root.Close()
		return nil, err
	}
	return s, nil
}

// fits reports whether n more bytes would fit now.
func (s *blobStore) fits(n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stored+s.pending+n <= s.limit
}

// usage returns the bytes stored and pending.
func (s *blobStore) usage() (stored, pending int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stored, s.pending
}

// put writes r to a new blob. Bytes are counted as they arrive, and the
// write fails with ErrBusy as soon as the store would overflow, so that
// slow uploads cannot hold storage they never fill. More than maxBytes
// bytes fail with ErrTooLarge. On error nothing is left behind.
func (s *blobStore) put(r io.Reader, maxBytes int64) (name string, n int64, err error) {
	name, w, err := s.create()
	if err != nil {
		return "", 0, err
	}
	cw := &countingWriter{s: s, w: w}
	n, err = io.Copy(cw, io.LimitReader(r, maxBytes+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxBytes {
		err = ErrTooLarge
	}
	s.mu.Lock()
	s.pending -= cw.n
	if err == nil {
		s.stored += n
	}
	s.mu.Unlock()
	if err != nil {
		_ = s.root.Remove(name)
		return "", 0, err
	}
	return name, n, nil
}

// countingWriter counts the bytes of one put as pending while they are
// written, and refuses them when the store would overflow.
type countingWriter struct {
	s *blobStore
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	s := c.s
	s.mu.Lock()
	if s.stored+s.pending+int64(len(p)) > s.limit {
		s.mu.Unlock()
		return 0, ErrBusy
	}
	s.pending += int64(len(p))
	c.n += int64(len(p))
	s.mu.Unlock()
	return c.w.Write(p)
}

// reservation is storage set aside for blobs of known length.
type reservation struct {
	s    *blobStore
	left int64
}

// reserve sets n bytes aside, or returns false if they do not fit.
func (s *blobStore) reserve(n int64) (*reservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stored+s.pending+n > s.limit {
		return nil, false
	}
	s.pending += n
	return &reservation{s: s, left: n}, true
}

// put writes exactly n bytes from r to a new blob and counts them as
// stored. Fewer bytes from r fail with ErrInvalidResult; on error nothing
// is left behind and the reservation is unchanged.
func (r *reservation) put(src io.Reader, n int64) (name string, err error) {
	if n > r.left {
		return "", fmt.Errorf("%w: %d bytes beyond the reservation", ErrInvalidResult, n-r.left)
	}
	s := r.s
	name, w, err := s.create()
	if err != nil {
		return "", err
	}
	written, err := io.Copy(w, io.LimitReader(src, n))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && written != n {
		err = fmt.Errorf("%w: %d of %d bytes", ErrInvalidResult, written, n)
	}
	if err != nil {
		_ = s.root.Remove(name)
		return "", err
	}
	r.left -= n
	s.mu.Lock()
	s.pending -= n
	s.stored += n
	s.mu.Unlock()
	return name, nil
}

// release returns the unused part of the reservation.
func (r *reservation) release() {
	r.s.mu.Lock()
	r.s.pending -= r.left
	r.s.mu.Unlock()
	r.left = 0
}

// remove deletes blob name of n bytes. An empty name does nothing.
func (s *blobStore) remove(name string, n int64) {
	if name == "" {
		return
	}
	// A failed remove cannot be retried usefully: the directory is a
	// private tmpfs that clear empties at the next start.
	_ = s.root.Remove(name)
	s.mu.Lock()
	s.stored -= n
	s.mu.Unlock()
}

// open opens a blob for reading.
func (s *blobStore) open(name string) (*os.File, error) {
	return s.root.Open(name)
}

// create opens a new blob with a random name and mode 0600.
func (s *blobStore) create() (string, *os.File, error) {
	name := newID()
	f, err := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return name, f, err
}

// clear deletes every blob.
func (s *blobStore) clear() error {
	entries, err := fs.ReadDir(s.root.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := s.root.Remove(e.Name()); err != nil {
			return err
		}
	}
	return nil
}
