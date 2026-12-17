package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/gin-gonic/gin"
)

// UpstreamUsageGrace lets an already-started response deliver its final usage
// after a disconnect. It never extends a transport deadline or delays retries.
const UpstreamUsageGrace = 2 * time.Second

func CloseResponseBodyGracefully(httpResponse *http.Response) {
	if httpResponse == nil || httpResponse.Body == nil {
		return
	}
	err := httpResponse.Body.Close()
	if err != nil {
		common.SysError(common.LogText("failed to close response body: %s", err.Error()))
	}
}

// ReadUpstreamResponseBody consumes and closes a buffered response, including
// failed reads. Count bytes after transport decompression; Content-Length can
// be missing or inaccurate. Never hand a truncated payload to usage parsers.
func ReadUpstreamResponseBody(resp *http.Response) ([]byte, error) {
	return readAndCloseResponse(resp, 64<<20)
}

func readAndCloseResponse(resp *http.Response, limit int64) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, fmt.Errorf("missing upstream response body")
	}
	defer CloseResponseBodyGracefully(resp)
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("upstream response body exceeds %d bytes", limit)
	}
	return body, nil
}

// UpstreamRequestID keeps the same ID in the database and in stream diagnostics.
func UpstreamRequestID(headers http.Header) string {
	for _, name := range []string{"apim-request-id", "x-ms-request-id", "x-request-id", common.RequestIdKey} {
		if id := relaycommon.UpstreamLogID(headers.Get(name)); id != "" {
			return id
		}
	}
	return ""
}

// ShouldCopyUpstreamHeader checks whether a given upstream response header
// should be copied to the client response. It returns false for Content-Length
// (managed separately) and X-Oneapi-Request-Id (to preserve the local instance
// ID). When the upstream header is X-Oneapi-Request-Id, the value is captured
// into the Gin context unless the HTTP transport already captured a preferred ID.
func ShouldCopyUpstreamHeader(c *gin.Context, k string, v []string) bool {
	if strings.EqualFold(k, "Content-Length") {
		return false
	}
	if strings.EqualFold(k, common.RequestIdKey) {
		if c != nil && len(v) > 0 && c.GetString(common.UpstreamRequestIdKey) == "" {
			if id := relaycommon.UpstreamLogID(v[0]); id != "" {
				c.Set(common.UpstreamRequestIdKey, id)
			}
		}
		return false
	}
	return true
}

func IOCopyBytesGracefully(c *gin.Context, src *http.Response, data []byte) {
	if c.Writer == nil {
		return
	}

	body := io.NopCloser(bytes.NewBuffer(data))

	// We shouldn't set the header before we parse the response body, because the parse part may fail.
	// And then we will have to send an error response, but in this case, the header has already been set.
	// So the httpClient will be confused by the response.
	// For example, Postman will report error, and we cannot check the response at all.
	if src != nil {
		for k, v := range src.Header {
			if !ShouldCopyUpstreamHeader(c, k, v) {
				continue
			}
			c.Writer.Header().Set(k, v[0])
		}
	}

	// set Content-Length header manually BEFORE calling WriteHeader
	c.Writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))

	// Write header with status code (this sends the headers)
	if src != nil {
		c.Writer.WriteHeader(src.StatusCode)
	} else {
		c.Writer.WriteHeader(http.StatusOK)
	}

	n, err := io.Copy(c.Writer, body)
	if err != nil {
		logger.LogError(c, common.LogText("failed to copy response body: %s", err.Error()))
	}
	value, _ := c.Get(shadowReplyKey)
	shadow, _ := value.(*RouteShadow)
	if shadow == nil {
		c.Writer.Flush()
		return
	}
	// A client can close immediately after receiving a Content-Length reply,
	// while the relay is still settling. Snapshot cancellation before flushing.
	ready := err == nil && n > 0 && n == int64(len(data)) && c.Request.Context().Err() == nil
	c.Writer.Flush()
	shadow.reply = shadowReplyInterrupted
	if ready && ResponseFlushError(c.Writer) == nil {
		shadow.reply = shadowReplyComplete
	}
}

// ResponseFlushError checks for a stored write failure after flushing Gin
// and any middleware buffers. Gin's Flush discards the transport error.
func ResponseFlushError(writer http.ResponseWriter) error {
	for {
		if flusher, ok := writer.(interface{ FlushError() error }); ok {
			return flusher.FlushError()
		}
		unwrapper, ok := writer.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		writer = unwrapper.Unwrap()
	}
}
