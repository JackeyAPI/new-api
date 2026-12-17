package common

import (
	"math"
	"strconv"

	"github.com/gin-gonic/gin"
)

type PageInfo struct {
	Page     int `json:"page"`      // page num 页码
	PageSize int `json:"page_size"` // page size 页大小

	Total int `json:"total"` // 总条数，后设置
	Items any `json:"items"` // 数据，后设置
}

func (p *PageInfo) GetStartIdx() int {
	return (p.Page - 1) * p.PageSize
}

func (p *PageInfo) GetEndIdx() int {
	return p.Page * p.PageSize
}

func (p *PageInfo) GetPageSize() int {
	return p.PageSize
}

func (p *PageInfo) GetPage() int {
	return p.Page
}

func (p *PageInfo) SetTotal(total int) {
	p.Total = total
}

func (p *PageInfo) SetItems(items any) {
	p.Items = items
}

func GetPageQuery(c *gin.Context) *PageInfo {
	page, _ := ParsePageQuery(c)
	return page
}

// ParsePageQuery always bounds LIMIT and both page indices. The second
// result lets endpoints that reject negative input preserve that behavior.
func ParsePageQuery(c *gin.Context) (*PageInfo, bool) {
	page, _ := strconv.Atoi(c.Query("p"))
	size := ItemsPerPage
	for _, key := range []string{"page_size", "ps", "size"} {
		if n, _ := strconv.Atoi(c.Query(key)); n != 0 {
			size = n
			break
		}
	}
	valid := page >= 0 && size >= 0
	size = min(max(1, size), 100)
	page = min(max(1, page), math.MaxInt/size)
	return &PageInfo{Page: page, PageSize: size}, valid
}
