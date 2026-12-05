package printable_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/amp-labs/amp-common/http/printable"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trackedBody is a request or response body that counts the bytes read from it and records Close.
type trackedBody struct {
	reader io.Reader
	read   int
	closed bool
}

func newTrackedBody(data []byte) *trackedBody {
	return &trackedBody{reader: bytes.NewReader(data)}
}

func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += n

	return n, err
}

func (b *trackedBody) Close() error {
	b.closed = true

	return nil
}

func newRequest(t *testing.T, contentType string, body io.ReadCloser, contentLength int64) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com", http.NoBody)
	require.NoError(t, err)

	req.Header.Set("Content-Type", contentType)
	req.Body = body
	req.ContentLength = contentLength

	return req
}

func TestRequest_WithReadLimit_ReadsOnlyTheStartOfALargeBody(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("a", 1<<20))
	body := newTrackedBody(data)
	req := newRequest(t, "text/plain", body, int64(len(data)))

	payload, err := printable.Request(req, nil, printable.WithReadLimit(1024))
	require.NoError(t, err)
	require.NotNil(t, payload)

	// One byte past the limit tells it the body goes on; nothing more is read.
	assert.Equal(t, 1025, body.read)
	assert.Equal(t, strings.Repeat("a", 1024), payload.Content)
	assert.False(t, payload.Base64)
	assert.Equal(t, int64(len(data)), payload.Length)
	assert.Equal(t, int64(1024), payload.TruncatedLength)
	assert.True(t, payload.IsTruncated())

	// The body still reads in full, and closing it closes the original.
	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
	require.NoError(t, req.Body.Close())
	assert.True(t, body.closed)
}

func TestRequest_WithReadLimit_UnknownLength(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("b", 4096))
	req := newRequest(t, "text/plain", newTrackedBody(data), -1)

	payload, err := printable.Request(req, nil, printable.WithReadLimit(100))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.Equal(t, int64(-1), payload.Length)
	assert.Equal(t, int64(100), payload.TruncatedLength)
	assert.True(t, payload.IsTruncated())

	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
}

func TestRequest_WithReadLimit_WrongDeclaredLengthCountsAsUnknown(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("c", 500))
	req := newRequest(t, "text/plain", newTrackedBody(data), 50)

	payload, err := printable.Request(req, nil, printable.WithReadLimit(100))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.Equal(t, int64(-1), payload.Length)
	assert.Equal(t, int64(100), payload.TruncatedLength)
}

func TestRequest_WithReadLimit_ShortBodyIsUnchanged(t *testing.T) {
	t.Parallel()

	data := `{"name":"test","count":3}`

	limited, err := printable.Request(
		newRequest(t, "application/json", newTrackedBody([]byte(data)), int64(len(data))),
		nil, printable.WithReadLimit(1024))
	require.NoError(t, err)

	unlimited, err := printable.Request(
		newRequest(t, "application/json", newTrackedBody([]byte(data)), int64(len(data))), nil)
	require.NoError(t, err)

	assert.Equal(t, unlimited, limited)
	assert.False(t, limited.IsTruncated())
	assert.Equal(t, data, limited.Content)
}

func TestRequest_WithReadLimit_BodyExactlyAtTheLimit(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("d", 64))
	req := newRequest(t, "text/plain", newTrackedBody(data), int64(len(data)))

	payload, err := printable.Request(req, nil, printable.WithReadLimit(64))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.False(t, payload.IsTruncated())
	assert.Equal(t, int64(64), payload.Length)
	assert.Equal(t, string(data), payload.Content)
}

func TestRequest_WithReadLimit_DoesNotSplitAUTF8Character(t *testing.T) {
	t.Parallel()

	// "é" is two bytes; a limit of 10 cuts it in half.
	data := []byte(strings.Repeat("x", 9) + "é" + strings.Repeat("y", 100))
	req := newRequest(t, "application/json", newTrackedBody(data), int64(len(data)))

	payload, err := printable.Request(req, nil, printable.WithReadLimit(10))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.False(t, payload.Base64, "a cut character must not make the body look binary")
	assert.Equal(t, strings.Repeat("x", 9), payload.Content)
	assert.Equal(t, int64(9), payload.TruncatedLength)
	assert.Equal(t, int64(len(data)), payload.Length)

	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
}

func TestResponse_WithReadLimit_BinaryBody(t *testing.T) {
	t.Parallel()

	data := make([]byte, 300)
	for i := range data {
		data[i] = byte(i)
	}

	body := newTrackedBody(data)
	resp := &http.Response{
		Header:        http.Header{"Content-Type": []string{"application/octet-stream"}},
		Body:          body,
		ContentLength: int64(len(data)),
	}

	payload, err := printable.Response(resp, nil, printable.WithReadLimit(10))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.True(t, payload.Base64)
	assert.Equal(t, base64.StdEncoding.EncodeToString(data[:10]), payload.Content)
	assert.Equal(t, int64(10), payload.TruncatedLength)
	assert.Equal(t, int64(300), payload.Length)
	assert.Equal(t, 11, body.read)

	rest, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
	require.NoError(t, resp.Body.Close())
	assert.True(t, body.closed)
}

func TestRequest_WithReadLimit_PrereadBody(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("e", 100))
	req := newRequest(t, "text/plain", http.NoBody, int64(len(data)))

	payload, err := printable.Request(req, data, printable.WithReadLimit(10))
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.Equal(t, strings.Repeat("e", 10), payload.Content)
	assert.Equal(t, int64(100), payload.Length)
	assert.Equal(t, int64(10), payload.TruncatedLength)

	// As before, the request body is set to the pre-read bytes.
	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
}

func TestRequest_NoBodyIsKept(t *testing.T) {
	t.Parallel()

	req := newRequest(t, "text/plain", http.NoBody, 0)

	payload, err := printable.Request(req, nil, printable.WithReadLimit(10))
	require.NoError(t, err)
	assert.Nil(t, payload)
	assert.Equal(t, http.NoBody, req.Body)
}

func TestRequest_WithoutReadLimit_ReadsAllAndKeepsClose(t *testing.T) {
	t.Parallel()

	data := []byte(strings.Repeat("f", 5000))
	body := newTrackedBody(data)
	req := newRequest(t, "text/plain", body, int64(len(data)))

	payload, err := printable.Request(req, nil)
	require.NoError(t, err)
	require.NotNil(t, payload)

	assert.Equal(t, len(data), body.read)
	assert.False(t, payload.IsTruncated())
	assert.Equal(t, string(data), payload.Content)

	rest, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	assert.Equal(t, data, rest)
	require.NoError(t, req.Body.Close())
	assert.True(t, body.closed)
}

var errBrokenBody = errors.New("broken body")

// brokenBody returns some bytes, then an error.
type brokenBody struct {
	data []byte
	done bool
}

func (b *brokenBody) Read(p []byte) (int, error) {
	if b.done {
		return 0, errBrokenBody
	}

	b.done = true

	return copy(p, b.data), nil
}

func (b *brokenBody) Close() error { return nil }

func TestRequest_ReadErrorLeavesTheBodyAsItWas(t *testing.T) {
	t.Parallel()

	req := newRequest(t, "text/plain", &brokenBody{data: []byte("partial")}, -1)

	_, err := printable.Request(req, nil, printable.WithReadLimit(1024))
	require.ErrorIs(t, err, errBrokenBody)

	// Whoever reads the body next sees the same bytes, then the same error.
	rest, err := io.ReadAll(req.Body)
	require.ErrorIs(t, err, errBrokenBody)
	assert.Equal(t, "partial", string(rest))
}
