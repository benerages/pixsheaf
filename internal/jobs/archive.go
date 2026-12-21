package jobs

import (
	"bytes"
	"fmt"
	"io"
	"slices"

	"github.com/benerages/pixsheaf/internal/jobproto"
)

// Archive uploads (ADR 0022): the worker unpacks them in its sandbox and
// returns the list of entries and the accepted entries' bytes; the API
// stores each entry as a new file and queues the images.

// unzipRequest builds the task for an archive. m.mu must be held.
func (m *Manager) unzipRequest(f *file) jobproto.Request {
	j := f.job
	images := 0
	for _, g := range j.files {
		if g.kind == KindImage {
			images++
		}
	}
	// Uploads the job still expects were promised a place when it was
	// created, so the archive must leave room for them.
	outstanding := j.expected - j.uploads
	return jobproto.Request{
		Op:            jobproto.OpUnzip,
		InputBytes:    f.inBytes,
		MaxEntries:    m.lim.MaxArchiveEntries,
		MaxFiles:      m.lim.MaxFiles - images - outstanding,
		MaxEntryBytes: m.lim.MaxUploadBytes,
		// The archive itself stops counting once it is unpacked.
		MaxTotalBytes: max(m.lim.MaxJobBytes-(j.bytes-f.inBytes), 0),
	}
}

// entryFile is an unpacked entry before it is attached to its job.
type entryFile struct {
	name   string
	blob   string
	bytes  int64
	format string
	code   string
	msg    string
}

// completeArchive stores the entries of an unpacked archive and queues
// the images among them.
func (m *Manager) completeArchive(f *file, resp jobproto.Response, output io.Reader) error {
	if resp.Error != nil {
		m.mu.Lock()
		m.failLocked(f, resp.Error.Code, resp.Error.Message)
		m.mu.Unlock()
		return nil
	}
	if err := m.validEntries(resp); err != nil {
		m.mu.Lock()
		m.failLocked(f, jobproto.CodeInternal, "the worker returned an invalid archive listing")
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	// Free the uploaded archive blob before reserving storage for its
	// extracted entries.
	m.removeInput(f)
	res, ok := m.blobs.reserve(resp.OutputBytes)
	if !ok {
		m.failLocked(f, jobproto.CodeTooLarge, "the server's storage is full; retry later")
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	entries, err := m.storeEntries(resp.Entries, output, res)
	res.release()
	m.mu.Lock()
	defer m.mu.Unlock()
	j := f.job
	cleanupEntries := func(list []entryFile) {
		for _, e := range list {
			m.blobs.remove(e.blob, e.bytes)
		}
	}
	if err != nil || f.status != FileProcessing || m.jobs[j.id] != j {
		cleanupEntries(entries)
		if err != nil {
			m.failLocked(f, jobproto.CodeInternal, "the archive entries could not be stored")
		}
		return err
	}
	// Check the file-count and job-size limits again: another archive or
	// upload may have been added to the job since the worker got its limits.
	if len(entries) > m.unzipRequest(f).MaxFiles {
		cleanupEntries(entries)
		m.failLocked(f, jobproto.CodeTooManyFiles, m.tooManyFiles())
		return nil
	}
	j.bytes -= f.inBytes
	f.status = FileDone
	for _, e := range entries {
		if e.code == "" && j.bytes+e.bytes > m.lim.MaxJobBytes {
			m.blobs.remove(e.blob, e.bytes)
			e.blob, e.bytes = "", 0
			e.code, e.msg = jobproto.CodeTooLarge, skipMessage(jobproto.CodeTooLarge)
		}
		g := &file{
			job: j, id: newID(), kind: KindImage, archive: f.id, index: len(j.files),
			name: e.name, input: e.blob, inBytes: e.bytes, inFormat: e.format,
		}
		j.files = append(j.files, g)
		switch {
		case e.code != "":
			g.status, g.errCode, g.errMsg = FileFailed, e.code, e.msg
			m.filesFailed[e.code]++
		default:
			g.status = FileQueued
			j.bytes += e.bytes
			m.queue.push(g)
		}
	}
	m.signal()
	return nil
}

// tooManyFiles is the message for an archive that does not fit into its job.
func (m *Manager) tooManyFiles() string {
	return fmt.Sprintf("the job would have more than %d files, counting the uploads it still expects", m.lim.MaxFiles)
}

// validEntries checks the listing from the worker, which is untrusted. The
// room left in the job is not checked here: it may have shrunk since the
// worker got its limits.
func (m *Manager) validEntries(resp jobproto.Response) error {
	if len(resp.Entries) > m.lim.MaxFiles {
		return fmt.Errorf("%w: %d entries for %d files", ErrInvalidResult, len(resp.Entries), m.lim.MaxFiles)
	}
	var total int64
	for _, e := range resp.Entries {
		switch {
		case e.Code != "" && (!slices.Contains(jobproto.SkipCodes, e.Code) || e.Bytes != 0):
			return fmt.Errorf("%w: skipped entry with code %q and %d bytes", ErrInvalidResult, e.Code, e.Bytes)
		case e.Code == "" && (e.Bytes < 0 || e.Bytes > m.lim.MaxUploadBytes):
			return fmt.Errorf("%w: entry of %d bytes", ErrInvalidResult, e.Bytes)
		}
		total += e.Bytes
	}
	if total != resp.OutputBytes {
		return fmt.Errorf("%w: entries add up to %d, output has %d bytes", ErrInvalidResult, total, resp.OutputBytes)
	}
	return nil
}

// storeEntries reads the accepted entries from output into new blobs
// within res, and sniffs them. Entries that are not allowed images become
// failed files.
func (m *Manager) storeEntries(listing []jobproto.ArchiveEntry, output io.Reader, res *reservation) ([]entryFile, error) {
	out := make([]entryFile, 0, len(listing))
	for _, e := range listing {
		ef := entryFile{name: e.Name, code: e.Code}
		if ef.code == "" && !AllowedExtension(e.Name) {
			ef.code = jobproto.CodeUnsupportedFormat
		}
		if ef.code != "" {
			ef.msg = skipMessage(ef.code)
			out = append(out, ef)
			// The worker streams every entry it accepted; skip the bytes
			// of an entry that is rejected here.
			if e.Code == "" {
				if _, err := io.CopyN(io.Discard, output, e.Bytes); err != nil {
					return out, err
				}
			}
			continue
		}
		var head bytes.Buffer
		blob, err := res.put(io.TeeReader(output, &limitedWriter{w: &head, n: SniffLen}), e.Bytes)
		if err != nil {
			return out, err
		}
		ef.blob, ef.bytes = blob, e.Bytes
		switch ef.format = Sniff(head.Bytes()); {
		case ef.format == "":
			ef.code, ef.msg = jobproto.CodeUnsupportedFormat, "the file is not an allowed image format"
		case m.FormatDisabled(ef.format):
			ef.code, ef.msg = jobproto.CodeFormatDisabled, "this image format is disabled on this server"
		case ef.format == FormatZip:
			ef.code, ef.msg = jobproto.CodeArchiveEntryUnsupported, skipMessage(jobproto.CodeArchiveEntryUnsupported)
		}
		if ef.code != "" {
			m.blobs.remove(ef.blob, ef.bytes)
			ef.blob, ef.bytes = "", 0
		}
		out = append(out, ef)
	}
	return out, nil
}

func skipMessage(code string) string {
	switch code {
	case jobproto.CodeArchiveEntryUnsupported:
		return "symbolic links, encrypted entries, and nested archives are not supported"
	case jobproto.CodeTooLarge:
		return "the entry is too large or compressed too strongly"
	case jobproto.CodeUnsupportedFormat:
		return "the file name must end in an image extension such as .jpg or .png"
	default:
		return "the entry could not be read"
	}
}

// limitedWriter keeps the first n bytes written to it.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		if _, err := l.w.Write(p[:k]); err != nil {
			return 0, err
		}
		l.n -= k
	}
	return len(p), nil
}
