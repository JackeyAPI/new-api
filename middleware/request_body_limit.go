package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

func AnonymousRequestBodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		maxBytes := common.GetAnonymousRequestBodyLimitBytes()
		if maxBytes <= 0 || c.Request.Body == nil {
			c.Next()
			return
		}

		originalBody := c.Request.Body
		limitedBody, err := readAnonymousRequestBody(originalBody, maxBytes)
		_ = originalBody.Close()
		if err != nil {
			if common.IsRequestBodyTooLargeError(err) {
				c.AbortWithStatus(http.StatusRequestEntityTooLarge)
				return
			}
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}

		c.Request.Body = io.NopCloser(bytes.NewReader(limitedBody))
		c.Request.ContentLength = int64(len(limitedBody))
		c.Next()
	}
}

func readAnonymousRequestBody(body io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, common.ErrRequestBodyTooLarge
	}
	return data, nil
}

// Enforce the limit before a JSON decoder can allocate for an incoming string.
// Reading through the limit also rejects trailing bytes and chunked requests.
func OwnedChannelWriteBodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Body == nil {
			return
		}
		limit := int64(1 << 20)
		switch c.FullPath() {
		case "/api/channel", "/api/channel/", "/api/owned-channel/", "/api/owned-channel/:id", "/api/owned-channel/:id/keys":
			// 256 Vertex service accounts can take 3 MiB before JSON
			// escaping. Keep status, tag and delete requests at 1 MiB.
			if c.Request.Method != http.MethodDelete {
				limit = 4 << 20
			}
		}
		if c.Request.ContentLength > limit {
			c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			return
		}
		body := http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		data, err := io.ReadAll(body)
		_ = body.Close()
		if err != nil {
			var limitError *http.MaxBytesError
			if errors.As(err, &limitError) {
				c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			} else {
				c.AbortWithStatus(http.StatusBadRequest)
			}
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(data))
	}
}
