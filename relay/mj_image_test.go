package relay

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMJImageContentBoundary(t *testing.T) {
	for _, tc := range []struct {
		code  int
		value string
		size  int64
		want  int
	}{
		{200, "<html>private</html>", 0, 415}, {200, "<svg></svg>", 0, 415}, {500, "private", 0, 502}, {302, "", 0, 502}, {200, "GIF89a", maxMJImageBytes + 1, 502}, {200, "GIF89a", 6, 200},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeMJImage(c, &http.Response{StatusCode: tc.code, ContentLength: tc.size, Body: io.NopCloser(strings.NewReader(tc.value))})
		c.Writer.WriteHeaderNow()
		require.Equal(t, tc.want, w.Code)
		require.NotContains(t, w.Body.String(), "private")
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/mj/image/test", nil)
	RelayMidjourneyImage(c)
	c.Writer.WriteHeaderNow()
	require.Equal(t, 404, w.Code)
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
}
