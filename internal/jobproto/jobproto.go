// Package jobproto defines the messages between the worker supervisor and a
// job process (ADR 0006). Each direction carries one length-prefixed JSON
// header followed by raw bytes: the request header is followed by the input
// image, the response header by the output.
package jobproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// MaxHeaderBytes bounds a header in either direction. A request carries
// the pipeline, which may embed an image watermark of up to 1 MiB in
// base64 (about 1.4 MB); a response may list the entries of an archive.
const MaxHeaderBytes = 4 << 20

// Op selects what a job process does.
type Op string

// Operations understood by the job process.
const (
	// OpInspect reads only the image header: format, size, and pages.
	OpInspect Op = "inspect"
	// OpSandboxCheck reports the restrictions in effect inside the job
	// process; used by the container self-check.
	OpSandboxCheck Op = "sandbox-check"
	// OpProcess runs a pipeline and returns the encoded result.
	OpProcess Op = "process"
	// OpUnzip checks a ZIP archive and returns its files (ADR 0022): the
	// response lists the entries, and the output is the accepted entries
	// concatenated in that order.
	OpUnzip Op = "unzip"
)

// Request is sent by the supervisor.
type Request struct {
	Op Op `json:"op"`
	// InputBytes is the exact number of input bytes after the header.
	InputBytes int64 `json:"inputBytes"`
	// MaxPixels bounds width x height x pages of the input for OpInspect
	// and OpProcess; zero means no limit.
	MaxPixels int64 `json:"maxPixels,omitempty"`
	// MaxOutputPixels bounds intermediate and final results of OpProcess.
	MaxOutputPixels int64 `json:"maxOutputPixels,omitempty"`
	// MaxFrames bounds the frames of animated GIF and WebP input; zero
	// means the hard limit (imaging.MaxFrames).
	MaxFrames int `json:"maxFrames,omitempty"`
	// Archive limits for OpUnzip (see archive.Limits).
	MaxEntries    int   `json:"maxEntries,omitempty"`
	MaxFiles      int   `json:"maxFiles,omitempty"`
	MaxEntryBytes int64 `json:"maxEntryBytes,omitempty"`
	MaxTotalBytes int64 `json:"maxTotalBytes,omitempty"`
	// DisabledFormats are input formats the operator disabled
	// (PIXSHEAF_DISABLE_FORMATS, ADR 0016); the job process refuses them
	// and keeps their loaders blocked.
	DisabledFormats []string `json:"disabledFormats,omitempty"`
	// Pipeline is the pipeline document for OpProcess (api/openapi.yaml).
	// The job process validates it again.
	Pipeline json.RawMessage `json:"pipeline,omitempty"`
}

// Response is sent by the job process.
type Response struct {
	Error   *Error         `json:"error,omitempty"`
	Image   *ImageInfo     `json:"image,omitempty"`
	Output  *ImageInfo     `json:"output,omitempty"`
	Sandbox *SandboxReport `json:"sandbox,omitempty"`
	// Entries lists the files of an archive (OpUnzip).
	Entries []ArchiveEntry `json:"entries,omitempty"`
	// OutputBytes is the exact number of output bytes after the header.
	OutputBytes int64 `json:"outputBytes"`
}

// SandboxReport describes the restrictions observed inside a job process
// (filled by sandbox.Probe, checked by the worker at startup).
type SandboxReport struct {
	// LandlockABI is the Landlock ABI version the kernel supports; 0 means
	// Landlock is unavailable.
	LandlockABI int `json:"landlockAbi"`
	// SocketDenied: creating a socket fails with EPERM (seccomp).
	SocketDenied bool `json:"socketDenied"`
	// ExecDenied: execve fails with EPERM (seccomp).
	ExecDenied bool `json:"execDenied"`
	// PidfdDenied: pidfd_open fails with EPERM (seccomp), so the process
	// cannot take file descriptors from other processes.
	PidfdDenied bool `json:"pidfdDenied"`
	// FileCreateDenied: creating a file in the temporary directory fails
	// (Landlock).
	FileCreateDenied bool `json:"fileCreateDenied"`
	// OutsideReadDenied: listing "/" fails (Landlock).
	OutsideReadDenied bool `json:"outsideReadDenied"`

	CoreLimit      uint64 `json:"coreLimit"`
	FileSizeLimit  uint64 `json:"fileSizeLimit"`
	OpenFilesLimit uint64 `json:"openFilesLimit"`
	MemoryLimit    uint64 `json:"memoryLimit"`
	CPULimit       uint64 `json:"cpuLimit"`
}

// Task is a request leased to a worker by the API, with its input. The
// worker supervisor receives the request and input over the task
// transport and passes them on to a job process.
type Task struct {
	ID      string
	Request Request
	// Input is open for reading; the caller closes it.
	Input *os.File
}

// Errors of the API's task source for a worker's result.
var (
	ErrUnknownTask   = errors.New("jobproto: unknown or expired task")
	ErrInvalidResult = errors.New("jobproto: invalid result from worker")
)

// Error codes of a failed file. They are the API's FileError codes
// (api/openapi.yaml); a test keeps Codes and the specification in sync.
const (
	CodeUnsupportedFormat       = "unsupported_format"
	CodeFormatDisabled          = "format_disabled"
	CodeTooLarge                = "too_large"
	CodeTooManyPixels           = "too_many_pixels"
	CodeTooManyFrames           = "too_many_frames"
	CodeDecodeFailed            = "decode_failed"
	CodeEncodeFailed            = "encode_failed"
	CodeMemoryLimit             = "memory_limit_exceeded"
	CodeTargetUnreachable       = "target_size_unreachable"
	CodeStepNotApplicable       = "step_not_applicable"
	CodeTimeout                 = "timeout"
	CodeTooManyFiles            = "too_many_files"
	CodeArchiveInvalid          = "archive_invalid"
	CodeArchiveEntryUnsupported = "archive_entry_unsupported"
	CodeInternal                = "internal"
)

// Codes lists every error code, in the order of the specification.
var Codes = []string{
	CodeUnsupportedFormat, CodeFormatDisabled, CodeTooLarge, CodeTooManyPixels, CodeTooManyFrames,
	CodeDecodeFailed, CodeEncodeFailed, CodeMemoryLimit, CodeTargetUnreachable, CodeStepNotApplicable,
	CodeTimeout, CodeTooManyFiles, CodeArchiveInvalid, CodeArchiveEntryUnsupported, CodeInternal,
}

// SkipCodes are the codes a worker may give for a skipped archive entry.
var SkipCodes = []string{CodeArchiveEntryUnsupported, CodeTooLarge, CodeArchiveInvalid}

// Error describes why a job failed. Messages never contain file contents.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ArchiveEntry is one file of an unpacked archive. Code is empty for an
// accepted entry and a FileError code for a skipped one.
type ArchiveEntry struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Code  string `json:"code,omitempty"`
}

// ImageInfo describes an image header.
type ImageInfo struct {
	Format string `json:"format"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Pages  int    `json:"pages"`
}

// WriteHeader writes v as a length-prefixed JSON header.
func WriteHeader(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxHeaderBytes {
		return fmt.Errorf("jobproto: header of %d bytes exceeds %d", len(b), MaxHeaderBytes)
	}
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(b))) //nolint:gosec // G115: bounded by MaxHeaderBytes above
	if _, err := w.Write(size[:]); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// ReadHeader reads a length-prefixed JSON header into v. Unknown fields
// and trailing data inside the header are rejected.
func ReadHeader(r io.Reader, v any) error {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return fmt.Errorf("jobproto: reading header size: %w", err)
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > MaxHeaderBytes {
		return fmt.Errorf("jobproto: invalid header size %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return fmt.Errorf("jobproto: reading header: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("jobproto: decoding header: %w", err)
	}
	if dec.More() {
		return errors.New("jobproto: trailing data in header")
	}
	return nil
}
