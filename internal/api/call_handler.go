package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zubayermd-dev/ivy/internal/model"
	"github.com/zubayermd-dev/ivy/internal/repository"
	"github.com/zubayermd-dev/ivy/internal/worker"
	"gorm.io/gorm"
)

var (
	callClients   = make(map[*websocket.Conn]bool)
	callClientsMu sync.Mutex
)

type CallHandler struct {
	db   *gorm.DB
	repo *repository.CallRepository
	wm   *worker.Manager
}

func NewCallHandler(db *gorm.DB, wm *worker.Manager) *CallHandler {
	return &CallHandler{db: db, repo: repository.NewCallRepository(db), wm: wm}
}

func (h *CallHandler) ListCalls(c *gin.Context) {
	iccid := c.Query("iccid")
	direction := c.Query("direction")
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))

	list, total, err := h.repo.List(iccid, direction, page, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data":  list,
		"total": total,
		"page":  page,
		"limit": limit,
	})
}

// SyncFromModem triggers a buffer sync on the primary worker for the given ICCID.
func (h *CallHandler) SyncFromModem(c *gin.Context) {
	iccid := c.Param("iccid")
	if iccid == "" {
		iccid = c.Query("iccid")
	}
	w := h.wm.GetWorkerByICCID(iccid)
	if w == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "modem not active"})
		return
	}
	go w.SyncCallBuffers()
	c.JSON(http.StatusOK, gin.H{"status": "sync started"})
}

// BroadcastCall pushes a newly logged call over the WebSocket.
var BroadcastCall func(model.CallRecord)

// CallWebSocket upgrades a connection for call events.
func CallWebSocket(c *gin.Context) {
	conn, err := smsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	callClientsMu.Lock()
	callClients[conn] = true
	callClientsMu.Unlock()

	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
	callClientsMu.Lock()
	delete(callClients, conn)
	callClientsMu.Unlock()
	conn.Close()
}

func BroadcastCallImpl(call model.CallRecord) {
	callClientsMu.Lock()
	defer callClientsMu.Unlock()
	data, _ := json.Marshal(call)
	for conn := range callClients {
		if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
			conn.Close()
			delete(callClients, conn)
		}
	}
}

func (h *CallHandler) CreateCallRecord(c *gin.Context) {
	// Internal helper used by workers is not exposed; keep endpoint minimal.
	c.JSON(http.StatusMethodNotAllowed, gin.H{"error": "not allowed"})
}