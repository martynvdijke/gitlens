package handlers

import (
	"net/http"
	"strconv"

	"gitlens/internal/audit"

	"github.com/gin-gonic/gin"
)

func auditFilterFromRequest(c *gin.Context) audit.Filter {
	limit, _ := strconv.Atoi(c.Query("limit"))
	offset, _ := strconv.Atoi(c.Query("offset"))
	return audit.Filter{
		Actor:      c.Query("actor"),
		Action:     c.Query("action"),
		EntityType: c.Query("entity_type"),
		EntityID:   c.Query("entity_id"),
		IP:         c.Query("ip"),
		Status:     c.Query("status"),
		From:       c.Query("from"),
		To:         c.Query("to"),
		Limit:      limit,
		Offset:     offset,
	}
}

// AuditList serves GET /api/audit for admins: newest-first paginated audit
// rows with optional actor/action/entity/ip/status/date filters.
func (h *AdminHandler) AuditList(c *gin.Context) {
	f := auditFilterFromRequest(c)
	rows, total, err := audit.Query(c.Request.Context(), h.client, f)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load audit log"})
		return
	}
	entries := make([]audit.JSONEntry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, audit.ToJSONEntry(row))
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	c.JSON(http.StatusOK, gin.H{
		"entries": entries,
		"total":   total,
		"limit":   limit,
		"offset":  f.Offset,
	})
}

// AuditPage serves GET /admin/audit, an admin-only HTML viewer over the same
// query data.
func (h *AdminHandler) AuditPage(c *gin.Context) {
	f := auditFilterFromRequest(c)
	rows, total, err := audit.Query(c.Request.Context(), h.client, f)
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to load audit log")
		return
	}
	entries := make([]audit.JSONEntry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, audit.ToJSONEntry(row))
	}
	c.HTML(http.StatusOK, "admin_audit.html", gin.H{
		"Entries":    entries,
		"Total":      total,
		"Filter":     f,
		"PrevOffset": maxInt(0, f.Offset-len(entries)),
		"NextOffset": f.Offset + len(entries),
		"HasNext":    f.Offset+len(entries) < total,
	})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
