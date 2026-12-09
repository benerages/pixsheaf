// Package jobs keeps the jobs of the API in memory: their files on a
// tmpfs directory, the queue of files waiting for a worker, and the leases
// of files a worker is processing (ADR 0007, ADR 0019).
//
// Nothing survives a restart. Files are stored under random names, never
// under the uploaded name, and are deleted as soon as they are no longer
// needed: inputs after processing, outputs after the download, everything
// when a job is deleted or expires.
package jobs

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

// Errors returned by Manager. The HTTP layer maps them to problem codes.
var (
	ErrNotFound     = errors.New("jobs: not found")
	ErrUnauthorized = errors.New("jobs: wrong or missing job token")
	ErrNotOpen      = errors.New("jobs: the job accepts no more uploads")
	ErrTooLarge     = errors.New("jobs: file too large")
	ErrJobTooLarge  = errors.New("jobs: job too large")
	ErrUnsupported  = errors.New("jobs: not an allowed image format")
	// ErrFormatDisabled: the operator disabled the upload's format.
	ErrFormatDisabled = errors.New("jobs: the format is disabled on this server")
	ErrBusy           = errors.New("jobs: the queue is full")
	ErrNotReady       = errors.New("jobs: the job is not done")
	ErrNoResult       = errors.New("jobs: the job has no result")
	ErrUnknownTask    = jobproto.ErrUnknownTask
	ErrInvalidResult  = jobproto.ErrInvalidResult
	ErrTooManyJobs    = errors.New("jobs: too many open jobs")
	ErrShuttingDown   = errors.New("jobs: shutting down")
	ErrClientJobs     = errors.New("jobs: too many open jobs for this client")
)

// Limits are the operator limits enforced by the Manager.
type Limits struct {
	MaxUploadBytes  int64
	MaxJobBytes     int64
	MaxFiles        int
	MaxOutputBytes  int64
	MaxInputPixels  int64
	MaxOutputPixels int64
	MaxFrames       int
	// MaxConcurrency is the number of files processed at the same time
	// across all workers.
	MaxConcurrency int
	// MaxQueued is the number of files waiting for a worker; uploads beyond
	// it get ErrBusy.
	MaxQueued int
	// MaxJobs bounds the jobs kept in memory.
	MaxJobs int
	// MaxJobsPerClient bounds the open jobs of one client.
	MaxJobsPerClient int
	// MaxUploadsPerClient bounds the uploads one client sends at the same
	// time; further uploads get ErrBusy. Zero means no limit.
	MaxUploadsPerClient int
	// MaxQueuedPerClient bounds the files of one client that wait for a
	// worker, counting its uploads in progress; further uploads get
	// ErrBusy. Images unpacked from an archive are always queued. Zero
	// means no limit.
	MaxQueuedPerClient int
	// MaxArchiveBytes and MaxArchiveEntries bound one ZIP upload.
	MaxArchiveBytes   int64
	MaxArchiveEntries int
	// DisabledFormats are refused input formats (PIXSHEAF_DISABLE_FORMATS,
	// ADR 0016), as named by Sniff.
	DisabledFormats []string
	// MaxStoredBytes bounds all stored uploads and results together. It
	// must stay below the size of the tmpfs, so that a full disk shows up
	// as ErrBusy (503 with Retry-After) instead of a failed upload.
	MaxStoredBytes int64
	// TTL is the lifetime of a job that is not downloaded.
	TTL time.Duration
	// LeaseTimeout is how long a worker may take for one file before it is
	// failed with a timeout; it covers the job timeout plus transfer time.
	LeaseTimeout time.Duration
}

// Job and file states (api/openapi.yaml).
const (
	JobOpen       = "open"
	JobProcessing = "processing"
	JobDone       = "done"
	JobCanceled   = "canceled"

	FileQueued     = "queued"
	FileProcessing = "processing"
	FileDone       = "done"
	FileFailed     = "failed"
	FileCanceled   = "canceled"
)

// Manager holds all jobs. It is safe for concurrent use.
type Manager struct {
	// root confines every file operation to dir, so that no blob name can
	// reach a file outside it.
	root *os.Root
	lim  Limits
	now  func() time.Time

	mu    sync.Mutex
	jobs  map[string]*job
	queue *fairQueue
	// clientJobs counts the open jobs per client; addJob and removeJob
	// change it together with jobs. clientUploads counts the uploads in
	// progress per client.
	clientJobs    map[string]int
	clientUploads map[string]int
	// leases are the files held by workers; their number is bounded by
	// MaxConcurrency.
	leases map[string]*lease
	// stored counts the bytes of all blobs; receiving the bytes written so
	// far by uploads in progress.
	stored    int64
	receiving int64
	wake      chan struct{}
	closed    bool
	// Counters for the metrics endpoint (Stats).
	filesDone   uint64
	filesFailed map[string]uint64
}

type job struct {
	id          string
	tokenHash   [sha256.Size]byte
	pipeline    json.RawMessage
	expected    int
	naming      Naming
	client      string
	created     time.Time
	expires     time.Time
	files       []*file
	pending     int // uploads in progress
	uploads     int // finished uploads; an archive counts as one
	bytes       int64
	canceled    bool
	downloading bool
}

// File kinds (api/openapi.yaml).
const (
	KindImage   = "image"
	KindArchive = "archive"
)

type file struct {
	job      *job
	id       string
	kind     string
	archive  string // ID of the archive an image came from
	index    int
	name     string // uploaded name, for naming only; never logged
	status   string
	input    string // blob name in Manager.root
	inBytes  int64
	inFormat string
	inWidth  int
	inHeight int
	output   string // blob name in Manager.root
	out      *jobproto.ImageInfo
	outBytes int64
	errCode  string
	errMsg   string
	// downloaded is set once the result was taken on its own.
	downloaded bool
}

type lease struct {
	file     *file
	deadline time.Time
}

// New returns a Manager that stores files in dir (a tmpfs directory that
// only this process uses; it is created with mode 0700 and emptied).
func New(dir string, lim Limits) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if err := clearDir(root); err != nil {
		_ = root.Close()
		return nil, err
	}
	lim.DisabledFormats = slices.Clone(lim.DisabledFormats)
	return &Manager{
		root:          root,
		lim:           lim,
		now:           time.Now,
		jobs:          map[string]*job{},
		leases:        map[string]*lease{},
		queue:         newFairQueue(),
		clientJobs:    map[string]int{},
		clientUploads: map[string]int{},
		wake:          make(chan struct{}),
		filesFailed:   map[string]uint64{},
	}, nil
}

// MaxResultBytes bounds the output of one task result: an image, or all
// entries of an archive (ADR 0022).
func (m *Manager) MaxResultBytes() int64 {
	return max(m.lim.MaxOutputBytes, m.lim.MaxJobBytes)
}

// Limits returns the configured limits.
func (m *Manager) Limits() Limits {
	lim := m.lim
	lim.DisabledFormats = slices.Clone(lim.DisabledFormats)
	return lim
}

// signal wakes all waiting Claim calls. m.mu must be held.
func (m *Manager) signal() {
	close(m.wake)
	m.wake = make(chan struct{})
}

// Create registers a job for an already validated pipeline and naming and
// returns it with its token. The token is not stored, only its hash.
// client is the opaque client key (ADR 0022).
func (m *Manager) Create(pipeline json.RawMessage, expected int, naming Naming, client string) (Job, string, error) {
	if expected < 1 || expected > m.lim.MaxFiles {
		return Job{}, "", fmt.Errorf("%w: expectedFiles must be between 1 and %d", ErrJobTooLarge, m.lim.MaxFiles)
	}
	if naming.Pattern == "" {
		naming.Pattern = "{name}"
	}
	if err := ValidatePattern(naming.Pattern); err != nil {
		return Job{}, "", err
	}
	id, token := newID(), newToken()
	now := m.now()
	j := &job{
		id:        id,
		tokenHash: sha256.Sum256([]byte(token)),
		pipeline:  slices.Clone(pipeline),
		expected:  expected,
		naming:    naming,
		client:    client,
		created:   now,
		expires:   now.Add(m.lim.TTL),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Job{}, "", ErrShuttingDown
	}
	if len(m.jobs) >= m.lim.MaxJobs {
		return Job{}, "", ErrTooManyJobs
	}
	if m.clientJobs[client] >= m.lim.MaxJobsPerClient {
		return Job{}, "", ErrClientJobs
	}
	m.addJob(j)
	return j.snapshot(), token, nil
}

// Authorize checks the token of a job in constant time. A missing job and a
// wrong token give different errors; the HTTP layer answers both with 404
// or 401 as the specification says.
func (m *Manager) Authorize(id, token string) error {
	m.mu.Lock()
	j, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	h := sha256.Sum256([]byte(token))
	if token == "" || subtle.ConstantTimeCompare(h[:], j.tokenHash[:]) != 1 {
		return ErrUnauthorized
	}
	return nil
}

// Get returns a snapshot of a job. The caller must have called Authorize.
func (m *Manager) Get(id string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return j.snapshot(), nil
}

// CloseUploads stops accepting further uploads for a job by lowering its
// expected file count to the uploads already received or in progress. The
// job then moves to processing or done as soon as in-flight uploads finish.
func (m *Manager) CloseUploads(id string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	if target := j.uploads + j.pending; target < j.expected {
		j.expected = target
		m.signal()
	}
	return j.snapshot(), nil
}

// AddFile stores an upload and queues it. r must already be limited
// by the caller to about MaxUploadBytes; AddFile enforces the exact
// limit. size is an upper bound of the upload's length, such as the
// request's Content-Length, or -1 if unknown.
//
// Storage is counted as the bytes arrive, not reserved up front, so that
// slow uploads cannot hold storage they never fill. An upload that would
// overflow the storage gets ErrBusy: before it starts if size says so,
// otherwise as soon as it reaches the limit.
func (m *Manager) AddFile(id, uploadedName string, r io.Reader, size int64) (File, error) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	switch {
	case !ok:
		m.mu.Unlock()
		return File{}, ErrNotFound
	case j.canceled || j.uploads+j.pending >= j.expected:
		m.mu.Unlock()
		return File{}, ErrNotOpen
	case m.queue.len() >= m.lim.MaxQueued,
		m.clientBusy(j.client),
		m.stored+m.receiving+max(min(size, m.maxUpload()), 1) > m.lim.MaxStoredBytes:
		m.mu.Unlock()
		return File{}, ErrBusy
	}
	j.pending++
	m.clientUploads[j.client]++
	m.mu.Unlock()

	acct := &receiver{m: m}
	path, n, format, err := m.store(r, acct)

	m.mu.Lock()
	defer m.mu.Unlock()
	j.pending--
	m.receiving -= acct.n
	if m.clientUploads[j.client]--; m.clientUploads[j.client] <= 0 {
		delete(m.clientUploads, j.client)
	}
	if err != nil {
		return File{}, err
	}
	if _, ok := m.jobs[id]; !ok || j.canceled {
		_ = m.root.Remove(path)
		return File{}, ErrNotFound
	}
	if j.bytes+n > m.lim.MaxJobBytes {
		_ = m.root.Remove(path)
		return File{}, ErrJobTooLarge
	}
	f := &file{
		job: j, id: newID(), kind: KindImage, index: len(j.files), name: uploadedName,
		status: FileQueued, input: path, inBytes: n, inFormat: format,
	}
	if format == FormatZip {
		f.kind = KindArchive
	}
	j.bytes += n
	m.stored += n
	j.uploads++
	j.files = append(j.files, f)
	m.queue.push(f)
	m.signal()
	return f.snapshot(), nil
}

// clientBusy reports whether client has as many uploads in progress, or
// files waiting for a worker, as its limits allow. m.mu must be held.
func (m *Manager) clientBusy(client string) bool {
	uploads := m.clientUploads[client]
	if m.lim.MaxUploadsPerClient > 0 && uploads >= m.lim.MaxUploadsPerClient {
		return true
	}
	return m.lim.MaxQueuedPerClient > 0 && m.queue.clientLen(client)+uploads >= m.lim.MaxQueuedPerClient
}

// receiver counts the bytes of one upload in Manager.receiving as they
// are written, and fails with ErrBusy when the storage would overflow.
type receiver struct {
	m *Manager
	w io.Writer
	n int64
}

func (r *receiver) Write(p []byte) (int, error) {
	m := r.m
	m.mu.Lock()
	if m.stored+m.receiving+int64(len(p)) > m.lim.MaxStoredBytes {
		m.mu.Unlock()
		return 0, ErrBusy
	}
	m.receiving += int64(len(p))
	r.n += int64(len(p))
	m.mu.Unlock()
	return r.w.Write(p)
}

// store writes an upload to a new blob through acct and sniffs its format.
func (m *Manager) store(r io.Reader, acct *receiver) (path string, n int64, format string, err error) {
	head := make([]byte, SniffLen)
	k, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", 0, "", err
	}
	head = head[:k]
	if format = Sniff(head); format == "" {
		return "", 0, "", ErrUnsupported
	}
	if m.FormatDisabled(format) {
		return "", 0, "", ErrFormatDisabled
	}
	path, w, err := m.create()
	if err != nil {
		return "", 0, "", err
	}
	limit := m.lim.MaxUploadBytes
	if format == FormatZip {
		limit = m.lim.MaxArchiveBytes
	}
	acct.w = w
	n, err = io.Copy(acct, io.MultiReader(bytesReader(head), io.LimitReader(r, limit-int64(k)+1)))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = ErrTooLarge
	}
	if err != nil {
		_ = m.root.Remove(path)
		return "", 0, "", err
	}
	return path, n, format, nil
}

// maxUpload is the largest single upload: an image or an archive.
func (m *Manager) maxUpload() int64 {
	return max(m.lim.MaxUploadBytes, m.lim.MaxArchiveBytes)
}

// create opens a new blob with a random name, mode 0600, and returns its
// name.
func (m *Manager) create() (string, *os.File, error) {
	name := newID()
	f, err := m.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	return name, f, err
}

// Task is one file handed to a worker.
type Task = jobproto.Task

// Claim waits until a file is queued and a processing slot is free, and
// leases it to the caller. It returns ctx.Err() when ctx ends first.
func (m *Manager) Claim(ctx context.Context) (Task, error) {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return Task{}, ErrShuttingDown
		}
		if m.queue.len() > 0 && len(m.leases) < m.lim.MaxConcurrency {
			f := m.queue.pop()
			in, err := m.root.Open(f.input)
			if err != nil {
				m.failLocked(f, jobproto.CodeInternal, "the upload could not be read")
				m.mu.Unlock()
				continue
			}
			req := jobproto.Request{
				Op:              jobproto.OpProcess,
				InputBytes:      f.inBytes,
				MaxPixels:       m.lim.MaxInputPixels,
				MaxOutputPixels: m.lim.MaxOutputPixels,
				MaxFrames:       m.lim.MaxFrames,
				DisabledFormats: slices.Clone(m.lim.DisabledFormats),
				Pipeline:        f.job.pipeline,
			}
			if f.kind == KindArchive {
				req = m.unzipRequest(f)
				if req.MaxFiles < 1 {
					_ = in.Close()
					m.failLocked(f, jobproto.CodeTooManyFiles, fmt.Sprintf("the job already has %d files", m.lim.MaxFiles))
					m.mu.Unlock()
					continue
				}
			}
			id := newID()
			f.status = FileProcessing
			m.leases[id] = &lease{file: f, deadline: m.now().Add(m.lim.LeaseTimeout)}
			t := Task{ID: id, Input: in, Request: req}
			m.mu.Unlock()
			return t, nil
		}
		wake := m.wake
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return Task{}, ctx.Err()
		case <-wake:
		}
	}
}

// Complete records a worker's result for a task. output must deliver
// exactly resp.OutputBytes bytes when resp.Error is nil.
func (m *Manager) Complete(taskID string, resp jobproto.Response, output io.Reader) error {
	m.mu.Lock()
	l, ok := m.leases[taskID]
	if ok {
		delete(m.leases, taskID)
		m.signal()
	}
	m.mu.Unlock()
	if !ok {
		return ErrUnknownTask
	}
	f := l.file
	if f.kind == KindArchive {
		return m.completeArchive(f, resp, output)
	}

	if resp.Error != nil {
		m.mu.Lock()
		if resp.Image != nil && resp.Image.Width > 0 && resp.Image.Height > 0 {
			f.inWidth, f.inHeight = resp.Image.Width, resp.Image.Height
		}
		m.failLocked(f, resp.Error.Code, resp.Error.Message)
		m.mu.Unlock()
		return nil
	}
	if err := validResult(resp, m.lim.MaxOutputBytes); err != nil {
		m.mu.Lock()
		m.failLocked(f, jobproto.CodeInternal, "the worker returned an invalid result")
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	// The worker has finished reading the input; free its space before
	// storing the result, and reserve the output bytes against MaxStoredBytes.
	m.removeInput(f)
	if m.stored+m.receiving+resp.OutputBytes > m.lim.MaxStoredBytes {
		m.failLocked(f, jobproto.CodeTooLarge, "the server's storage is full; retry later")
		m.mu.Unlock()
		return nil
	}
	m.receiving += resp.OutputBytes
	m.mu.Unlock()

	path, w, err := m.create()
	var n int64
	if err == nil {
		n, err = io.Copy(w, io.LimitReader(output, resp.OutputBytes))
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err == nil && n != resp.OutputBytes {
			err = fmt.Errorf("%w: %d of %d output bytes", ErrInvalidResult, n, resp.OutputBytes)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.receiving -= resp.OutputBytes
	if err != nil {
		if path != "" {
			_ = m.root.Remove(path)
		}
		m.failLocked(f, jobproto.CodeInternal, "the result could not be stored")
		return err
	}
	if f.status != FileProcessing || m.jobs[f.job.id] != f.job {
		// Canceled, deleted, or timed out in the meantime.
		_ = m.root.Remove(path)
		return nil
	}
	if resp.Image != nil && resp.Image.Width > 0 && resp.Image.Height > 0 {
		f.inWidth, f.inHeight = resp.Image.Width, resp.Image.Height
	}
	f.status = FileDone
	m.filesDone++
	f.output, f.out, f.outBytes = path, resp.Output, n
	m.stored += n
	m.signal()
	return nil
}

func validResult(resp jobproto.Response, maxBytes int64) error {
	o := resp.Output
	switch {
	case o == nil:
		return fmt.Errorf("%w: no output info", ErrInvalidResult)
	case extensions[o.Format] == "":
		return fmt.Errorf("%w: output format %q", ErrInvalidResult, o.Format)
	case o.Width < 1 || o.Height < 1 || o.Pages < 1:
		return fmt.Errorf("%w: output size", ErrInvalidResult)
	case resp.OutputBytes < 1 || resp.OutputBytes > maxBytes:
		return fmt.Errorf("%w: %d output bytes", ErrInvalidResult, resp.OutputBytes)
	}
	return nil
}

// failLocked marks a file failed and drops its input. A code that is not
// one of the API's (from a misbehaving worker, for example) becomes
// CodeInternal. m.mu must be held.
func (m *Manager) failLocked(f *file, code, msg string) {
	if f.status == FileCanceled || f.status == FileDone {
		return
	}
	if !knownCodes[code] {
		code, msg = jobproto.CodeInternal, "the worker reported an unknown error"
	}
	m.removeInput(f)
	f.status, f.errCode, f.errMsg = FileFailed, code, msg
	m.filesFailed[code]++
	m.signal()
}

func (m *Manager) removeInput(f *file) {
	if f.input != "" {
		_ = m.root.Remove(f.input)
		f.input = ""
		m.stored -= f.inBytes
	}
}

func (m *Manager) removeOutput(f *file) {
	if f.output != "" {
		_ = m.root.Remove(f.output)
		f.output = ""
		m.stored -= f.outBytes
	}
}

// Download is the result of a done job: a *FileDownload for a job
// created with one expected image upload, otherwise an *ArchiveDownload.
// The caller sends it and then calls Release.
type Download interface {
	// Release deletes the results of the download. It must be called once
	// the download has been sent (or has failed).
	Release()
	isDownload()
}

// FileDownload is one result, sent as is.
type FileDownload struct {
	File        *os.File
	Size        int64
	Name        string
	ContentType string
	release     func()
}

// Release deletes the result.
func (d *FileDownload) Release() { d.release() }

func (*FileDownload) isDownload() {}

// ArchiveDownload is the results of a job, sent as a ZIP archive.
type ArchiveDownload struct {
	// Entries are the processed files with their paths inside the archive.
	Entries []ZipEntry
	// Files are all files of the job, for the report; OutputName is set
	// for the files in Entries only.
	Files   []File
	JobID   string
	Created time.Time
	release func()
}

// Release deletes the results in the archive.
func (d *ArchiveDownload) Release() { d.release() }

func (*ArchiveDownload) isDownload() {}

// ZipEntry is one result inside a ZIP download.
type ZipEntry struct {
	Path  string
	Index int
	Size  int64
	blob  string
}

// TakeFile hands out the result of one done file once, for example a
// single file of a batch. The result is deleted when Release is called;
// the file stays in the job with downloaded set, and the job's ZIP
// download leaves it out.
func (m *Manager) TakeFile(jobID, fileID string) (*FileDownload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, err := m.fileLocked(jobID, fileID)
	if err != nil || f.job.downloading {
		return nil, ErrNotFound
	}
	switch {
	case f.downloaded:
		return nil, ErrNotFound
	case f.status != FileDone:
		return nil, ErrNotReady
	}
	d, err := m.takeOutput(f)
	if err != nil {
		return nil, err
	}
	f.downloaded = true
	m.signal()
	return d, nil
}

// takeOutput opens the result of f and detaches it from f, so that
// deleting the job keeps it until the download is released; it stays
// counted in the stored bytes until then. m.mu must be held.
func (m *Manager) takeOutput(f *file) (*FileDownload, error) {
	out, err := m.root.Open(f.output)
	if err != nil {
		return nil, err
	}
	blob, size := f.output, f.outBytes
	f.output = ""
	return &FileDownload{
		File: out, Size: size, Name: path.Base(f.outputName(uniqueNames{})), ContentType: ContentType(f.out.Format),
		release: func() { m.releaseBlobs(ZipEntry{blob: blob, Size: size}) },
	}, nil
}

// releaseBlobs deletes detached results and stops counting their bytes.
func (m *Manager) releaseBlobs(entries ...ZipEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range entries {
		_ = m.root.Remove(e.blob)
		m.stored -= e.Size
	}
}

// OpenEntry opens a result of an archive download for reading.
func (m *Manager) OpenEntry(e ZipEntry) (*os.File, error) {
	return m.root.Open(e.blob)
}

// TakeDownload hands out the result of a done job once. The job is
// removed at once, so a second request gets ErrNotFound; its results stay
// on disk until Release.
func (m *Manager) TakeDownload(id string) (Download, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok || j.downloading {
		return nil, ErrNotFound
	}
	if j.status() != JobDone {
		return nil, ErrNotReady
	}

	if j.expected == 1 && len(j.files) == 1 && j.files[0].kind == KindImage {
		f := j.files[0]
		if f.downloaded {
			// The sole result was already taken via TakeFile; remove the job
			// so it does not occupy a client job slot until TTL.
			m.deleteLocked(j)
			return nil, ErrNotFound
		}
		if f.status != FileDone {
			return nil, ErrNoResult
		}
		d, err := m.takeOutput(f)
		if err != nil {
			return nil, err
		}
		j.downloading = true
		m.deleteLocked(j)
		return d, nil
	}

	// One pass names the archive entries and takes the snapshots for the
	// report; only files in the archive get an OutputName.
	d := &ArchiveDownload{JobID: j.id, Created: j.created, Files: make([]File, 0, len(j.files))}
	names := uniqueNames{}
	j.eachImagePosition(func(f *file, index, total int) {
		s := f.snapshotUnnamed()
		if f.status == FileDone && f.output != "" {
			s.OutputName = f.outputNameAt(index, total, names)
			d.Entries = append(d.Entries, ZipEntry{Path: s.OutputName, Index: f.index, Size: f.outBytes, blob: f.output})
			// Detach the result so that deleting the job keeps it until
			// Release.
			f.output = ""
		}
		d.Files = append(d.Files, s)
	})
	j.downloading = true
	m.deleteLocked(j)
	entries := d.Entries
	d.release = func() { m.releaseBlobs(entries...) }
	return d, nil
}

// addJob registers j and counts it for its client. m.mu must be held.
func (m *Manager) addJob(j *job) {
	m.jobs[j.id] = j
	m.clientJobs[j.client]++
}

// removeJob unregisters j and its count for its client. m.mu must be held.
func (m *Manager) removeJob(j *job) {
	delete(m.jobs, j.id)
	if m.clientJobs[j.client]--; m.clientJobs[j.client] <= 0 {
		delete(m.clientJobs, j.client)
	}
}

// Delete cancels a job and removes all of its data.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return ErrNotFound
	}
	m.deleteLocked(j)
	return nil
}

// deleteLocked removes a job, its queued files, and its blobs. Files a
// worker holds are discarded when the worker reports. m.mu must be held.
func (m *Manager) deleteLocked(j *job) {
	j.canceled = true
	m.removeJob(j)
	m.queue.remove(func(f *file) bool { return f.job == j })
	for _, f := range j.files {
		m.removeInput(f)
		m.removeOutput(f)
		if f.status == FileQueued || f.status == FileProcessing {
			f.status = FileCanceled
		}
	}
	m.signal()
}

// GetFile returns a snapshot of one file of a job.
func (m *Manager) GetFile(jobID, fileID string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, err := m.fileLocked(jobID, fileID)
	if err != nil {
		return File{}, err
	}
	return f.snapshot(), nil
}

// CancelFile stops one file and deletes its data. A failed file keeps its
// status; any other file is marked canceled and its input and output are
// deleted so that it is not part of the download.
func (m *Manager) CancelFile(jobID, fileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, err := m.fileLocked(jobID, fileID)
	if err != nil {
		return err
	}
	m.queue.remove(func(q *file) bool { return q == f })
	m.removeInput(f)
	m.removeOutput(f)
	if f.status != FileFailed {
		f.status = FileCanceled
	}
	m.signal()
	return nil
}

func (m *Manager) fileLocked(jobID, fileID string) (*file, error) {
	j, ok := m.jobs[jobID]
	if !ok {
		return nil, ErrNotFound
	}
	for _, f := range j.files {
		if f.id == fileID {
			return f, nil
		}
	}
	return nil, ErrNotFound
}

// Changes returns a channel that is closed at the next change of any job.
// Callers take a snapshot after receiving it and call Changes again.
func (m *Manager) Changes() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.wake
}

// Sweep expires jobs past their lifetime and leases past their deadline.
// The API calls it periodically.
func (m *Manager) Sweep() {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for id, l := range m.leases {
		if now.After(l.deadline) {
			delete(m.leases, id)
			m.failLocked(l.file, jobproto.CodeTimeout, "processing took too long")
			changed = true
		}
	}
	for _, j := range m.jobs {
		if now.After(j.expires) {
			m.deleteLocked(j)
			changed = true
		}
	}
	if changed {
		m.signal()
	}
}

// Run calls Sweep every interval until ctx ends.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sweep()
		}
	}
}

// Close deletes all jobs and their files and wakes all waiting claims.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, j := range m.jobs {
		m.deleteLocked(j)
	}
	m.signal()
	return clearDir(m.root)
}

func clearDir(root *os.Root) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := root.Remove(e.Name()); err != nil {
			return err
		}
	}
	return nil
}

// FormatDisabled reports whether the operator disabled input format.
func (m *Manager) FormatDisabled(format string) bool {
	return slices.Contains(m.lim.DisabledFormats, format)
}
