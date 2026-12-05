package httplogger_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/amp-labs/amp-common/http/httplogger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingBody is a body that counts the bytes read from it.
type countingBody struct {
	reader io.Reader
	read   int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += n

	return n, err
}

func (b *countingBody) Close() error { return nil }

// loggedBody returns the "body" object of the one line in logBuffer.
func loggedBody(t *testing.T, logBuffer *bytes.Buffer) map[string]any {
	t.Helper()

	var line struct {
		Details map[string]any `json:"details"`
	}

	require.NoError(t, json.Unmarshal(logBuffer.Bytes(), &line))

	body, ok := line.Details["body"].(map[string]any)
	require.True(t, ok, "body is an object: %v", line.Details["body"])

	return body
}

func TestLogRequest_ReadsNoMoreOfTheBodyThanItLogs(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("a", 1<<20))
	body := &countingBody{reader: bytes.NewReader(data)}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example.com/upload", http.NoBody)
	require.NoError(t, err)

	req.Header.Set("Content-Type", "text/plain")
	req.Body = body
	req.ContentLength = int64(len(data))

	var logBuffer bytes.Buffer

	params := &httplogger.LogRequestParams{
		Logger:               slog.New(slog.NewJSONHandler(&logBuffer, nil)),
		DefaultLevel:         slog.LevelInfo,
		IncludeBody:          true,
		BodyTruncationLength: 1000,
	}

	httplogger.LogRequest(t.Context(), req, nil, "corr-1", params)

	assert.Equal(t, 1001, body.read, "the logger reads one byte past what it logs, and no more")

	logged := loggedBody(t, &logBuffer)
	assert.Equal(t, strings.Repeat("a", 1000), logged["content"])
	assert.InDelta(t, float64(len(data)), logged["length"], 0)
	assert.InDelta(t, 1000, logged["truncatedLength"], 0)

	// The request still sends the whole body.
	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
}

func TestLogResponse_ReadsNoMoreOfTheBodyThanItLogs(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("b", 1<<20))
	body := &countingBody{reader: bytes.NewReader(data)}

	resp := &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": []string{"text/plain"}},
		Body:          body,
		ContentLength: -1,
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/download", nil)
	require.NoError(t, err)

	var logBuffer bytes.Buffer

	params := &httplogger.LogResponseParams{
		Logger:       slog.New(slog.NewJSONHandler(&logBuffer, nil)),
		DefaultLevel: slog.LevelInfo,
		IncludeBody:  true,
	}

	httplogger.LogResponse(t.Context(), resp, nil, http.MethodGet, "corr-1", req.URL, params)

	assert.Equal(t, httplogger.DefaultTruncationLength+1, body.read,
		"the logger reads one byte past the default truncation length, and no more")

	logged := loggedBody(t, &logBuffer)
	assert.InDelta(t, -1, logged["length"], 0, "a chunked response has no declared size")
	assert.InDelta(t, httplogger.DefaultTruncationLength, logged["truncatedLength"], 0)

	// The caller still reads the whole response.
	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
}
