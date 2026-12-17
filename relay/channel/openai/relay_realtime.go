package openai

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

type realtimeFrame struct {
	client  bool
	message []byte
	err     error
}

// Only the session loop owns Gin, plugin state, token counters and both
// writers. The socket readers transfer one frame at a time without retaining
// audio in an unused queue. Every send is interruptible, including on panic.
func readRealtime(ctx context.Context, conn *websocket.Conn, client bool, frames chan<- realtimeFrame) {
	send := func(frame realtimeFrame) bool {
		select {
		case frames <- frame:
			return true
		case <-ctx.Done():
			return false
		}
	}
	defer func() {
		if r := recover(); r != nil {
			send(realtimeFrame{err: fmt.Errorf("realtime reader: %v", r)})
		}
	}()
	for {
		_, msg, err := conn.ReadMessage()
		if !send(realtimeFrame{client: client, message: msg, err: err}) || err != nil {
			return
		}
	}
}

func OpenaiRealtimeHandler(c *gin.Context, info *relaycommon.RelayInfo) (*types.NewAPIError, *dto.RealtimeUsage) {
	if info == nil || info.ClientWs == nil || info.TargetWs == nil {
		return types.NewError(fmt.Errorf("invalid websocket connection"), types.ErrorCodeBadResponse), nil
	}
	info.IsStream = true
	client, target := info.ClientWs, info.TargetWs
	ctx, cancel := context.WithCancel(c.Request.Context())
	closeBoth := sync.OnceFunc(func() { _ = client.Close(); _ = target.Close() })
	stop := context.AfterFunc(ctx, closeBoth)
	frames := make(chan realtimeFrame)
	var readers sync.WaitGroup
	defer func() { stop(); cancel(); closeBoth(); readers.Wait() }()
	readers.Go(func() { readRealtime(ctx, client, true, frames) })
	readers.Go(func() { readRealtime(ctx, target, false, frames) })

	var err error
	write := func(conn *websocket.Conn, msg []byte) {
		if err != nil {
			return
		}
		if err = conn.SetWriteDeadline(time.Now().Add(30 * time.Second)); err == nil {
			err = conn.WriteMessage(websocket.TextMessage, msg)
		}
	}
	plugins := requestplugin.NewRealtime(c, info, func(msg []byte) { write(client, msg) }, func(msg []byte) { write(target, msg) })
	if plugins != nil {
		defer plugins.Close(info)
	}
	var local, total dto.RealtimeUsage
	var previousQuota int
	for err == nil && ctx.Err() == nil {
		var frame realtimeFrame
		select {
		case frame = <-frames:
		case <-ctx.Done():
			continue
		}
		if frame.err != nil {
			err = frame.err
			break
		}
		var event dto.RealtimeEvent
		if err = common.Unmarshal(frame.message, &event); err != nil {
			break
		}
		if frame.client {
			if plugins != nil {
				patched, dropped := plugins.ClientEvent(event.Type, frame.message)
				if dropped || err != nil {
					continue
				}
				if patched != nil {
					frame.message = patched
					event = dto.RealtimeEvent{}
					if err = common.Unmarshal(patched, &event); err != nil {
						break
					}
				}
			}
			if event.Type == dto.RealtimeEventTypeSessionUpdate && event.Session != nil && event.Session.Tools != nil {
				info.RealtimeTools = event.Session.Tools
			}
			if err = countRealtimeEvent(info, event, &local, true); err != nil {
				break
			}
			write(target, frame.message)
			continue
		}
		info.SetFirstResponseTime()
		var upstream *dto.RealtimeUsage
		var delta int
		switch event.Type {
		case dto.RealtimeEventTypeResponseDone:
			if event.Response != nil {
				upstream = event.Response.Usage
			}
			if upstream == nil {
				if err = countRealtimeEvent(info, event, &local, true); err != nil {
					break
				}
				mergeRealtimeUsage(info, &total, &local)
			} else {
				mergeRealtimeUsage(info, &total, upstream)
			}
			// Commit this round to the cumulative usage exactly once, even
			// when the funding check stops the session before the next turn.
			info.IsFirstRequest = false
			local = dto.RealtimeUsage{}
			var quota int
			quota, err = service.PreWssConsumeQuota(c, info, &total)
			delta = max(0, quota-previousQuota)
			previousQuota = quota
		case dto.RealtimeEventTypeSessionUpdated, dto.RealtimeEventTypeSessionCreated:
			if event.Session != nil {
				info.InputAudioFormat = common.GetStringIfEmpty(event.Session.InputAudioFormat, info.InputAudioFormat)
				info.OutputAudioFormat = common.GetStringIfEmpty(event.Session.OutputAudioFormat, info.OutputAudioFormat)
			}
		default:
			err = countRealtimeEvent(info, event, &local, false)
		}
		if err != nil {
			break
		}
		if plugins != nil {
			plugins.ServerEvent(event.Type, frame.message, upstream, delta)
		} else {
			write(client, frame.message)
		}
	}
	if err != nil && ctx.Err() == nil && !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		logger.LogError(c, common.LogText("realtime error: %s", err.Error()))
	}
	// A disconnect with partial local usage goes through the single final
	// settlement. No independent debit or second charge on response.done.
	mergeRealtimeUsage(info, &total, &local)
	return nil, &total
}

func countRealtimeEvent(info *relaycommon.RelayInfo, event dto.RealtimeEvent, local *dto.RealtimeUsage, input bool) error {
	text, audio, err := service.CountTokenRealtime(info, event, info.UpstreamModelName)
	if err != nil {
		return err
	}
	if text == 0 && audio == 0 {
		return nil
	}
	part := dto.RealtimeUsage{TotalTokens: text + audio}
	if input {
		part.InputTokens = part.TotalTokens
		part.InputTokenDetails.TextTokens, part.InputTokenDetails.AudioTokens = text, audio
	} else {
		part.OutputTokens = part.TotalTokens
		part.OutputTokenDetails.TextTokens, part.OutputTokenDetails.AudioTokens = text, audio
	}
	mergeRealtimeUsage(info, local, &part)
	return nil
}

func mergeRealtimeUsage(info *relaycommon.RelayInfo, total, u *dto.RealtimeUsage) {
	add := func(dst *int, count int) {
		if count <= 0 {
			return
		}
		value, clamp := common.QuotaFromFloatChecked(float64(*dst) + float64(count))
		if info.QuotaClamp == nil {
			info.QuotaClamp = clamp
		}
		*dst = value
	}
	add(&total.TotalTokens, u.TotalTokens)
	add(&total.InputTokens, u.InputTokens)
	add(&total.OutputTokens, u.OutputTokens)
	add(&total.InputTokenDetails.CachedTokens, u.InputTokenDetails.CachedTokens)
	add(&total.InputTokenDetails.TextTokens, u.InputTokenDetails.TextTokens)
	add(&total.InputTokenDetails.AudioTokens, u.InputTokenDetails.AudioTokens)
	add(&total.OutputTokenDetails.TextTokens, u.OutputTokenDetails.TextTokens)
	add(&total.OutputTokenDetails.AudioTokens, u.OutputTokenDetails.AudioTokens)
	if total.TotalTokens < total.InputTokens || total.TotalTokens-total.InputTokens < total.OutputTokens {
		total.TotalTokens = total.InputTokens
		add(&total.TotalTokens, total.OutputTokens)
	}
}
