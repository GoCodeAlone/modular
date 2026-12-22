package httpclient

import (
	"errors"
	"fmt"
	"github.com/stretchr/testify/mock"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPFileLogsDoNotExposeCredentials(t *testing.T) {
	dir := t.TempDir()
	f, err := NewFileLogger(dir, new(MockLogger))
	require.NoError(t, err)
	req := []byte("GET /secret-path?key=query-secret HTTP/1.1\r\nAuthorization: Bearer auth-secret\r\nCookie: cookie-secret\r\nX-Unknown: unknown-secret\r\nContent-Type: application/json\r\n\r\n{\"password\":\"body-secret\"}")
	resp := []byte("HTTP/1.1 200 OK\r\nSet-Cookie: setcookie-secret\r\nContent-Type: application/json\r\n\r\nresponse-secret")
	require.NoError(t, f.LogRequest("request-1", req))
	require.NoError(t, f.LogResponse("request-1", resp))
	require.NoError(t, f.LogTransactionToFile("request-1", req, resp, time.Second, "https://user:userinfo-secret@example.com/secret-path?key=query-secret"))
	for _, section := range []string{"requests", "responses", "transactions"} {
		entries, err := os.ReadDir(filepath.Join(dir, section))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		p := filepath.Join(dir, section, entries[0].Name())
		contents, err := os.ReadFile(p)
		require.NoError(t, err)
		for _, secret := range []string{"secret-path", "query-secret", "auth-secret", "cookie-secret", "unknown-secret", "body-secret", "setcookie-secret", "response-secret", "userinfo-secret"} {
			assert.NotContains(t, string(contents), secret)
			assert.NotContains(t, p, secret)
		}
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(p)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0600), fi.Mode().Perm())
			due, err := os.Stat(filepath.Dir(p))
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0700), due.Mode().Perm())
		}
		assert.True(t, strings.Contains(string(contents), "GET") || strings.Contains(string(contents), "200"))
	}
}

func TestFileLoggingPreservesRequestResponseBodies(t *testing.T) {
	const reqBody = "request-body-credential"
	const respBody = "response-body-credential"
	dir := t.TempDir()
	logger := new(MockLogger)
	logger.On("Info", mock.Anything, mock.Anything).Return()
	logger.On("Error", mock.Anything, mock.Anything).Return()
	f, err := NewFileLogger(dir, logger)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, reqBody, string(data))
		assert.Equal(t, "Bearer authorization-credential", r.Header.Get("Authorization"))
		w.Header().Set("Set-Cookie", "cookie-credential")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, respBody)
	}))
	defer server.Close()
	transport := &loggingTransport{Transport: http.DefaultTransport, Logger: logger, FileLogger: f, LogHeaders: true, LogBody: true, LogToFile: true}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/path-credential?key=query-credential", strings.NewReader(reqBody))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer authorization-credential")
	resp, err := (&http.Client{Transport: transport}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, respBody, string(data))
	for _, section := range []string{"requests", "responses", "transactions"} {
		entries, err := os.ReadDir(filepath.Join(dir, section))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		content, err := os.ReadFile(filepath.Join(dir, section, entries[0].Name()))
		require.NoError(t, err)
		for _, secret := range []string{reqBody, respBody, "authorization-credential", "cookie-credential", "path-credential", "query-credential"} {
			assert.NotContains(t, string(content), secret)
		}
	}
}

type fileTestRoundTripper func(*http.Request) (*http.Response, error)

func (f fileTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFileModeUnavailableDoesNotFallBack(t *testing.T) {
	logger := new(MockLogger)
	logger.On("Info", mock.Anything, mock.Anything).Return()
	logger.On("Error", mock.Anything, mock.Anything).Return()
	secretErr := errors.New("transport-credential")
	tr := &loggingTransport{Logger: logger, LogToFile: true, LogBody: true, LogHeaders: true, Transport: fileTestRoundTripper(func(r *http.Request) (*http.Response, error) { return nil, secretErr })}
	req, err := http.NewRequest("secret-method", "https://example.test/path-credential?key=query-credential", strings.NewReader("body-credential"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "authorization-credential")
	_, err = tr.RoundTrip(req)
	require.ErrorIs(t, err, secretErr)
	for _, call := range logger.Calls {
		for _, secret := range []string{"transport-credential", "secret-method", "path-credential", "query-credential", "body-credential", "authorization-credential"} {
			assert.NotContains(t, fmt.Sprint(call.Arguments), secret)
		}
	}
}

func TestFileLogDirectoryPinnedAndPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode and symlink semantics")
	}
	parent := t.TempDir()
	base := filepath.Join(parent, "base")
	require.NoError(t, os.Mkdir(base, 0755))
	require.NoError(t, os.Mkdir(filepath.Join(base, "requests"), 0755))
	f, err := NewFileLogger(base, new(MockLogger))
	require.NoError(t, err)
	defer f.Close()
	info, err := os.Stat(filepath.Join(base, "requests"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	original := filepath.Join(base, "original-requests")
	require.NoError(t, os.Rename(filepath.Join(base, "requests"), original))
	outside := filepath.Join(parent, "outside")
	require.NoError(t, os.Mkdir(outside, 0700))
	require.NoError(t, os.Symlink(outside, filepath.Join(base, "requests")))
	require.NoError(t, f.LogRequest("id", []byte("GET /secret HTTP/1.1\r\n\r\n")))
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, entries)
	entries, err = os.ReadDir(original)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	_, err = NewFileLogger(base, new(MockLogger))
	require.Error(t, err)
	link := filepath.Join(parent, "linked-base")
	require.NoError(t, os.Symlink(outside, link))
	_, err = NewFileLogger(link, new(MockLogger))
	require.Error(t, err)
}
