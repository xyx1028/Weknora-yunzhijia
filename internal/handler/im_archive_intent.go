package handler

import (
	"context"
	"net"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/gin-gonic/gin"
)

// IMArchiveIntent is a local relay helper. It verifies the unmodified signed
// Yunzhijia message before sending its text to the channel's configured model.
func (h *IMHandler) IMArchiveIntent(c *gin.Context) {
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		c.Status(http.StatusForbidden)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	adapter, channel, err := h.imService.EnsureChannelAdapter(c.Param("channel_id"))
	if err != nil || channel == nil || channel.Platform != "yunzhijia" || im.ResolveMode(channel, "webhook") != "webhook" {
		c.Status(http.StatusNotFound)
		return
	}
	if err := adapter.VerifyCallback(c); err != nil {
		c.Status(http.StatusForbidden)
		return
	}
	msg, err := adapter.ParseCallback(c)
	if err != nil || msg == nil || msg.MessageID == "" || utf8.RuneCountInString(msg.Content) > 300 {
		c.Status(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Second)
	defer cancel()
	intent, err := h.imService.ClassifyArchiveIntent(ctx, channel, msg)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	c.JSON(http.StatusOK, intent)
}
