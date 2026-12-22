// Package httpclient provides a configurable HTTP client module for the modular framework.
package httpclient

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GoCodeAlone/modular"
)

var (
	errInvalidHTTPLogDirectory       = errors.New("invalid HTTP log directory")
	errCreateHTTPLogParent           = errors.New("failed to create HTTP log parent")
	errOpenHTTPLogParent             = errors.New("failed to open HTTP log parent")
	errCreatePrivateHTTPLogDirectory = errors.New("failed to create private HTTP log directory")
	errUnsafeHTTPLogDirectory        = errors.New("unsafe HTTP log directory")
	errOpenPrivateHTTPLogDirectory   = errors.New("failed to open private HTTP log directory")
	errVerifyHTTPLogDirectory        = errors.New("failed to verify HTTP log directory")
	errHTTPLogDirectoryChanged       = errors.New("HTTP log directory changed")
	errRestrictHTTPLogDirectory      = errors.New("failed to restrict HTTP log directory")
	errHTTPLogDirectoryUnavailable   = errors.New("HTTP log directory unavailable")
)

// sanitizeForFilename replaces unsafe filename characters and ensures no directory traversal or special segments are allowed.
func sanitizeForFilename(s string) string {
	// Replace path separators and common unsafe characters with '_'
	replacer := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		":", "_",
		"*", "_",
		"?", "_",
		"\"", "_",
		"<", "_",
		">", "_",
		"|", "_",
	)
	safe := replacer.Replace(s)

	// Remove any remaining possible ".." sequences (to prevent traversal)
	safe = strings.ReplaceAll(safe, "..", "_")

	// Optionally remove any non-alphanumeric, non-underscore, non-hyphen, non-dot characters.
	builder := strings.Builder{}
	for _, r := range safe {
		if ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9') || r == '_' || r == '-' || r == '.' {
			builder.WriteRune(r)
		} else {
			builder.WriteRune('_')
		}
	}
	safe = builder.String()

	// Limit length to 100 characters to avoid filesystem issues.
	if len(safe) > 100 {
		safe = safe[:100]
	}

	// Don't allow empty filenames.
	if len(strings.Trim(safe, "_-.")) == 0 {
		return ""
	}

	return safe
}

// FileLogger handles logging HTTP request and response data to files.
type FileLogger struct {
	baseDir     string
	logger      modular.Logger
	mu          sync.Mutex
	openFiles   map[string]*os.File
	requestDir  string
	responseDir string
	txnDir      string
	roots       map[string]*os.Root
}

// NewFileLogger creates a new file logger that writes HTTP data to files.
func NewFileLogger(baseDir string, logger modular.Logger) (*FileLogger, error) {
	// The configured base directory is trusted configuration. Pin its
	// parent and then the base itself; subsequent file operations never
	// resolve the original path or escape its pinned directory.
	absolute, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, errInvalidHTTPLogDirectory
	}
	parentPath := filepath.Dir(absolute)
	if err := os.MkdirAll(parentPath, 0700); err != nil {
		return nil, errCreateHTTPLogParent
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, errOpenHTTPLogParent
	}
	defer parent.Close()
	base, err := privateLogDirectory(parent, filepath.Base(absolute))
	if err != nil {
		return nil, err
	}
	defer base.Close()
	requestDir, responseDir, txnDir := "requests", "responses", "transactions"
	roots := make(map[string]*os.Root)
	for _, dir := range []string{requestDir, responseDir, txnDir} {
		root, err := privateLogDirectory(base, dir)
		if err != nil {
			for _, r := range roots {
				_ = r.Close()
			}
			return nil, err
		}
		roots[dir] = root
	}

	return &FileLogger{
		baseDir:     baseDir,
		logger:      logger,
		openFiles:   make(map[string]*os.File),
		requestDir:  requestDir,
		responseDir: responseDir,
		txnDir:      txnDir,
		roots:       roots,
	}, nil
}

// privateLogDirectory checks the actual opened directory identity and modes,
// then pins it. Existing non-private directories are restricted via the
// opened descriptor, not by a path-based chmod which could race a symlink.
func privateLogDirectory(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0700); err != nil && !os.IsExist(err) {
		return nil, errCreatePrivateHTTPLogDirectory
	}
	before, err := parent.Lstat(name)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, errUnsafeHTTPLogDirectory
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, errOpenPrivateHTTPLogDirectory
	}
	handle, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, errVerifyHTTPLogDirectory
	}
	defer handle.Close()
	actual, err := handle.Stat()
	if err != nil || !os.SameFile(before, actual) {
		root.Close()
		return nil, errHTTPLogDirectoryChanged
	}
	if runtime.GOOS != "windows" && actual.Mode().Perm() != 0700 {
		if err := handle.Chmod(0700); err != nil {
			root.Close()
			return nil, errRestrictHTTPLogDirectory
		}
	}
	return root, nil
}

// safeHTTPFileSummary intentionally retains only allowlisted protocol metadata.
// Raw paths, header values and bodies can carry credentials under arbitrary
// names, so regex-based redaction is insufficient at a persistence boundary.
func safeHTTPFileSummary(data []byte, response bool) string {
	if len(data) > 16384 {
		data = data[:16384]
	}
	line, remainder, _ := bytes.Cut(data, []byte("\n"))
	fields := strings.Fields(string(line))
	var b strings.Builder
	if response {
		if len(fields) >= 2 && (fields[0] == "HTTP" || strings.HasPrefix(fields[0], "HTTP/")) {
			if status, err := strconv.Atoi(fields[1]); err == nil && status >= 100 && status <= 599 {
				fmt.Fprintf(&b, "Status: %d %s\n", status, http.StatusText(status))
			}
		}
	} else if len(fields) > 0 {
		switch fields[0] {
		case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
			fmt.Fprintf(&b, "Method: %s\n", fields[0])
		}
	}
	// Bound header inspection; only fixed values and numeric lengths survive.
	for len(remainder) > 0 {
		var header []byte
		header, remainder, _ = bytes.Cut(remainder, []byte("\n"))
		header = bytes.TrimSuffix(header, []byte("\r"))
		if len(header) == 0 {
			break
		}
		name, value, found := bytes.Cut(header, []byte(":"))
		if !found {
			continue
		}
		switch strings.ToLower(string(name)) {
		case "content-length":
			if n, err := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64); err == nil && n >= 0 {
				fmt.Fprintf(&b, "Content-Length: %d\n", n)
			}
		case "content-encoding":
			if strings.EqualFold(strings.TrimSpace(string(value)), "gzip") {
				b.WriteString("[body omitted: Content-Encoding=gzip]\n")
			}
		}
		if b.Len() >= 1024 {
			break
		}
	}
	b.WriteString("[URL, headers and body omitted: sensitive data]\n")
	return b.String()
}

func (f *FileLogger) writePrivateLog(dir, label, id, content string) error {
	if sanitizeForFilename(id) == "" {
		return ErrUnsafeFilename
	}
	digest := sha256.Sum256([]byte(id))
	// The ID may be supplied by a caller; never incorporate its raw bytes.
	name := fmt.Sprintf("%s_%x_%d.log", label, digest[:16], time.Now().UnixNano())
	f.mu.Lock()
	defer f.mu.Unlock()
	root := f.roots[dir]
	if root == nil {
		return errHTTPLogDirectoryUnavailable
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) //nolint:gosec // name is generated solely from fixed labels, hashes and time
	if err != nil {
		return fmt.Errorf("failed to create private HTTP log: %w", err)
	}
	_, writeErr := file.WriteString(content)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("failed to write private HTTP log: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close private HTTP log: %w", closeErr)
	}
	return nil
}

// LogRequest writes safe request diagnostics to a private file.
func (f *FileLogger) LogRequest(id string, data []byte) error {
	return f.writePrivateLog(f.requestDir, "request", id, safeHTTPFileSummary(data, false))
}

// LogResponse writes safe response diagnostics to a private file.
func (f *FileLogger) LogResponse(id string, data []byte) error {
	return f.writePrivateLog(f.responseDir, "response", id, safeHTTPFileSummary(data, true))
}

// LogTransactionToFile writes safe request and response diagnostics to a private file.
// url remains accepted for source compatibility but is deliberately not persisted.
func (f *FileLogger) LogTransactionToFile(id string, reqData, respData []byte, duration time.Duration, _ string) error {
	digest := sha256.Sum256([]byte(id))
	content := fmt.Sprintf("Transaction ID: %x\nTime: %s\nDuration: %d ms\n\n----- REQUEST -----\n%s\n----- RESPONSE -----\n%s", digest[:16], time.Now().Format(time.RFC3339), duration.Milliseconds(), safeHTTPFileSummary(reqData, false), safeHTTPFileSummary(respData, true))
	return f.writePrivateLog(f.txnDir, "txn", id, content)
}

// Close closes any open files and cleans up resources.
func (f *FileLogger) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	var lastErr error
	for name, file := range f.openFiles {
		if err := file.Close(); err != nil {
			f.logger.Error("Failed to close log file",
				"file", name,
				"error", err,
			)
			lastErr = err
		}
		delete(f.openFiles, name)
	}

	for name, root := range f.roots {
		if err := root.Close(); err != nil {
			lastErr = err
		}
		delete(f.roots, name)
	}
	return lastErr
}
