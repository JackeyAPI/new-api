package vertex

import (
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// A region must fit in the first DNS label together with "-aiplatform".
var regionName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func ValidRegion(region string) bool {
	return len(region) <= 63-len("-aiplatform") && regionName.MatchString(region)
}

func GetModelRegion(other string, localModelName string) string {
	other = strings.TrimSpace(other)
	if !strings.HasPrefix(other, "{") {
		// Owned channels store a single region instead of a JSON map.
		return normalizeVertexRegion(other)
	}
	var regions map[string]string
	if common.UnmarshalJsonStr(other, &regions) != nil {
		return ""
	}
	if region, ok := regions[localModelName]; ok {
		return region
	}
	return regions["default"]
}
