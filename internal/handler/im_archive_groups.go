package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func (h *IMHandler) ListIMArchiveGroups(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok || tenantID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	groups, err := h.imService.ListArchiveGroups(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list archive groups"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": groups})
}

// DiscoverIMArchiveGroups lists selectable groups from the server's Yunzhijia CLI.
func (h *IMHandler) DiscoverIMArchiveGroups(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID, ok := ctx.Value(types.TenantIDContextKey).(uint64)
	if !ok || tenantID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	keyword := strings.TrimSpace(c.Query("keyword"))
	page, pageErr := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, sizeErr := strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(im.ArchiveGroupMaxPageSize)))
	if pageErr != nil || page < 1 || page > im.ArchiveGroupMaxPage ||
		sizeErr != nil || pageSize < 1 || pageSize > im.ArchiveGroupMaxPageSize ||
		utf8.RuneCountInString(keyword) > 120 || strings.ContainsRune(keyword, 0) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid group search parameters"})
		return
	}
	groups, err := im.DiscoverYunzhijiaGroups(ctx, tenantID, keyword, page, pageSize)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": groups})
}

func (h *IMHandler) CreateIMArchiveGroup(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok || tenantID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req struct {
		Name    string `json:"name"`
		GroupID string `json:"group_id"`
	}
	if c.ShouldBindJSON(&req) != nil || !im.ValidArchiveGroupName(req.Name) || !im.ValidArchiveGroupID(req.GroupID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a valid group name and Yunzhijia group ID are required"})
		return
	}
	group, err := h.imService.CreateArchiveGroup(c.Request.Context(), tenantID, req.Name, req.GroupID)
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) || strings.Contains(strings.ToLower(err.Error()), "unique") {
			c.JSON(http.StatusConflict, gin.H{"error": "this Yunzhijia group is already registered"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create archive group"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": group})
}

func (h *IMHandler) RenameIMArchiveGroup(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok || tenantID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if c.ShouldBindJSON(&req) != nil || !im.ValidArchiveGroupName(req.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a valid group name is required"})
		return
	}
	group, err := h.imService.RenameArchiveGroup(c.Request.Context(), tenantID, c.Param("id"), req.Name)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "archive group not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to rename archive group"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": group})
}

func (h *IMHandler) DeleteIMArchiveGroup(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok || tenantID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	found, err := h.imService.DeleteArchiveGroup(c.Request.Context(), tenantID, c.Param("id"))
	if errors.Is(err, im.ErrArchiveGroupInUse) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete archive group"})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "archive group not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}
