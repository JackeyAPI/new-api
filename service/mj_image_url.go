package service

import (
	"crypto/hmac"
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"net/url"
	"time"
)

const mjLinkTTL = 15 * time.Minute

func mjImageSignature(task *model.Midjourney, expiry int64) string {
	return common.GenerateHMAC(fmt.Sprintf("mj-image-v1\x00%d\x00%d\x00%d\x00%s\x00%s", task.Id, task.UserId, expiry, task.MjId, task.ImageUrl))
}

// Issued only from authorized task reads, including owner-scoped API reads.
// A regenerated image invalidates stale links even if the task id is reused.
func MidjourneyImageURL(task *model.Midjourney) string {
	if task == nil || task.Id <= 0 || task.UserId <= 0 || task.ImageUrl == "" || task.MjId == "" {
		return ""
	}
	expires := time.Now().Add(mjLinkTTL).Unix()
	return fmt.Sprintf("%s/mj/image/%s?row=%d&expires=%d&sig=%s", system_setting.ServerAddress, url.PathEscape(task.MjId), task.Id, expires, mjImageSignature(task, expires))
}
func ValidMidjourneyImage(task *model.Midjourney, id string, expires int64, sig string) bool {
	now := time.Now()
	return task != nil && task.UserId > 0 && task.MjId == id && id != "" && task.ImageUrl != "" && expires > now.Unix() && expires <= now.Add(mjLinkTTL).Unix() && hmac.Equal([]byte(sig), []byte(mjImageSignature(task, expires)))
}
