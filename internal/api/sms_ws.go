package api

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zubayermd-dev/ivy/internal/model"
)

var smsUpgrader = websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

var (
	smsClients   = make(map[*websocket.Conn]bool)
	smsClientsMu sync.Mutex
)

func SMSWebSocket(c *gin.Context) {
	conn, err := smsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	smsClientsMu.Lock()
	smsClients[conn] = true
	smsClientsMu.Unlock()

	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
	smsClientsMu.Lock()
	delete(smsClients, conn)
	smsClientsMu.Unlock()
	conn.Close()
}

func BroadcastSMS(sms model.SMS) {
	smsClientsMu.Lock()
	defer smsClientsMu.Unlock()
	data, _ := json.Marshal(sms)
	for conn := range smsClients {
		if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
			conn.Close()
			delete(smsClients, conn)
		}
	}
}
