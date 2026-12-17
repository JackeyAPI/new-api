package common

import (
	"math"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestGetPageQueryBounds(t *testing.T) {
	for _, tc := range []struct {
		query      string
		page, size int
	}{
		{"", 1, ItemsPerPage},
		{"p=-2&page_size=-1", 1, 1},
		{"ps=-5", 1, 1},
		{"size=-8", 1, 1},
		{"p=2&page_size=7&ps=5&size=3", 2, 7},
		{"p=0&page_size=0&ps=5&size=3", 1, 5},
		{"p=3&size=101", 3, 100},
		{"p=" + strconv.Itoa(math.MaxInt) + "&page_size=100", math.MaxInt / 100, 100},
	} {
		t.Run(tc.query, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("GET", "/api/log/?"+tc.query, nil)
			page := GetPageQuery(c)
			assert.Equal(t, tc.page, page.GetPage())
			assert.Equal(t, tc.size, page.GetPageSize())
			assert.Equal(t, (tc.page-1)*tc.size, page.GetStartIdx())
			assert.Equal(t, tc.page*tc.size, page.GetEndIdx())
		})
	}
}
