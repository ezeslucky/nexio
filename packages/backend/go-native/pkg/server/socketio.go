package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const eioRecordSeparator = "\x1e"

type sioSession struct {
	id         string
	ioID       string
	user       *UserInfo
	out        chan string
	wsSend     chan string
	mu         sync.Mutex
	wsUpgraded bool
	closed     bool
	closeOnce  sync.Once
	done       chan struct{}
}

func newSIOSession(user *UserInfo) *sioSession {
	return &sioSession{
		id:     "eio_" + randomHex(10),
		ioID:   "sio_" + randomHex(10),
		user:   user,
		out:    make(chan string, 64),
		wsSend: make(chan string, 64),
		done:   make(chan struct{}),
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (sess *sioSession) enqueue(pkt string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.closed {
		return
	}
	if sess.wsUpgraded {
		select {
		case sess.wsSend <- pkt:
		default:
		}
		return
	}
	select {
	case sess.out <- pkt:
	default:
	}
}

func (sess *sioSession) upgradeToWS() []string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.wsUpgraded = true
	var pending []string
	for {
		select {
		case pkt := <-sess.out:
			pending = append(pending, pkt)
		default:
			// Unblock any active polling GET with Engine.IO NOOP ("6")
			select {
			case sess.out <- "6":
			default:
			}
			return pending
		}
	}
}

func (sess *sioSession) close() {
	sess.closeOnce.Do(func() {
		sess.mu.Lock()
		sess.closed = true
		sess.mu.Unlock()
		close(sess.done)
	})
}

func (s *Server) getOrCreateSIOSession(sid string, user *UserInfo) (*sioSession, bool) {
	if sid != "" {
		s.sioMu.RLock()
		sess, ok := s.sioSessions[sid]
		s.sioMu.RUnlock()
		if ok {
			return sess, false
		}
	}
	sess := newSIOSession(user)
	s.sioMu.Lock()
	s.sioSessions[sess.id] = sess
	s.sioMu.Unlock()
	return sess, true
}

func (s *Server) deleteSIOSession(sid string) {
	s.sioMu.Lock()
	if sess, ok := s.sioSessions[sid]; ok {
		sess.close()
		delete(s.sioSessions, sid)
	}
	s.sioMu.Unlock()
}

func (s *Server) serveSocketIO(w http.ResponseWriter, r *http.Request) {
	u := s.getSessionUser(r)
	if s.cfg.RequireAuth && u == nil {
		writeJSONError(w, http.StatusUnauthorized, "AUTHENTICATION_REQUIRED", "Authentication required.")
		return
	}

	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		if r.URL.Query().Get("workspace_id") != "" && r.URL.Query().Get("doc_id") != "" {
			s.hub.HandleWS(w, r)
			return
		}
		s.handleSocketIOWS(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.Header().Set("Cache-Control", "no-store")

	sid := r.URL.Query().Get("sid")

	if r.Method == http.MethodGet {
		if sid == "" {
			sess, _ := s.getOrCreateSIOSession("", u)
			handshake := fmt.Sprintf(`0{"sid":"%s","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000,"maxPayload":1000000}`, sess.id)
			_, _ = w.Write([]byte(handshake))
			return
		}

		s.sioMu.RLock()
		sess, ok := s.sioSessions[sid]
		s.sioMu.RUnlock()
		if !ok {
			http.Error(w, "unknown sid", http.StatusBadRequest)
			return
		}

		select {
		case first := <-sess.out:
			pkts := []string{first}
		drain:
			for {
				select {
				case next := <-sess.out:
					pkts = append(pkts, next)
				default:
					break drain
				}
			}
			_, _ = w.Write([]byte(strings.Join(pkts, eioRecordSeparator)))
		case <-time.After(20 * time.Second):
			_, _ = w.Write([]byte("2"))
		case <-r.Context().Done():
		case <-sess.done:
			_, _ = w.Write([]byte("6"))
		}
		return
	}

	if r.Method == http.MethodPost {
		s.sioMu.RLock()
		sess, ok := s.sioSessions[sid]
		s.sioMu.RUnlock()
		if !ok {
			http.Error(w, "unknown sid", http.StatusBadRequest)
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, 10*1024*1024))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, pkt := range strings.Split(string(body), eioRecordSeparator) {
			if pkt != "" {
				s.processSocketIOPacket(sess, pkt)
			}
		}
		_, _ = w.Write([]byte("ok"))
		return
	}

	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handleSocketIOWS(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sid")
	u := s.getSessionUser(r)
	if s.cfg.RequireAuth && u == nil {
		writeJSONError(w, http.StatusUnauthorized, "AUTHENTICATION_REQUIRED", "Authentication required.")
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[Socket.IO WS] Upgrade error: %v", err)
		return
	}

	sess, isNew := s.getOrCreateSIOSession(sid, u)

	defer func() {
		conn.Close()
		s.deleteSIOSession(sess.id)
	}()

	var writeMu sync.Mutex
	writeText := func(msg string) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(websocket.TextMessage, []byte(msg))
	}

	if isNew {
		handshake := fmt.Sprintf(`0{"sid":"%s","upgrades":[],"pingInterval":25000,"pingTimeout":20000,"maxPayload":1000000}`, sess.id)
		if err := writeText(handshake); err != nil {
			return
		}
		sess.upgradeToWS()
	}

	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case pkt := <-sess.wsSend:
				if err := writeText(pkt); err != nil {
					return
				}
			case <-ticker.C:
				if err := writeText("2"); err != nil {
					return
				}
			case <-sess.done:
				return
			}
		}
	}()

	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType != websocket.TextMessage {
			continue
		}
		pkt := string(data)
		switch pkt {
		case "2probe":
			if err := writeText("3probe"); err != nil {
				return
			}
			continue
		case "5":
			pending := sess.upgradeToWS()
			for _, p := range pending {
				if err := writeText(p); err != nil {
					return
				}
			}
			continue
		case "2":
			if err := writeText("3"); err != nil {
				return
			}
			continue
		case "3":
			continue
		case "1", "41":
			return
		}
		s.processSocketIOPacket(sess, pkt)
	}
}

func (s *Server) processSocketIOPacket(sess *sioSession, pkt string) {
	if pkt == "2" {
		sess.enqueue("3")
		return
	}
	if pkt == "3" || pkt == "6" {
		return
	}
	if strings.HasPrefix(pkt, "40") {
		sess.enqueue(fmt.Sprintf(`40{"sid":"%s"}`, sess.ioID))
		return
	}
	if !strings.HasPrefix(pkt, "42") {
		return
	}

	rest := pkt[2:]
	idx := strings.IndexByte(rest, '[')
	if idx < 0 {
		return
	}

	prefix := rest[:idx]
	ackID := prefix
	if comma := strings.LastIndexByte(prefix, ','); comma >= 0 {
		ackID = prefix[comma+1:]
	}

	var args []json.RawMessage
	if err := json.Unmarshal([]byte(rest[idx:]), &args); err != nil || len(args) == 0 {
		return
	}

	var eventName string
	if err := json.Unmarshal(args[0], &eventName); err != nil {
		return
	}

	var payload map[string]any
	if len(args) > 1 {
		_ = json.Unmarshal(args[1], &payload)
	}

	resp := s.handleSocketIOEvent(sess.user, eventName, payload)
	if ackID != "" {
		encoded, err := json.Marshal([]any{resp})
		if err != nil {
			return
		}
		sess.enqueue("43" + ackID + string(encoded))
	}
}

func (s *Server) handleSocketIOEvent(u *UserInfo, eventName string, payload map[string]any) map[string]any {
	switch eventName {
	case "realtime:subscribe":
		topic, _ := payload["topic"].(string)
		return map[string]any{
			"data": map[string]any{
				"subscriptionId": "sub_" + topic,
			},
		}
	case "realtime:unsubscribe":
		return map[string]any{
			"data": map[string]any{"ok": true},
		}
	case "realtime:request":
		op, _ := payload["op"].(string)
		input, _ := payload["input"].(map[string]any)
		if wsID, _ := input["workspaceId"].(string); wsID != "" && s.cfg.RequireAuth && !s.hasWorkspaceAccess(u, wsID) {
			return map[string]any{
				"error": map[string]any{
					"name":    "ACTION_FORBIDDEN",
					"message": "Workspace access denied.",
				},
			}
		}
		return map[string]any{
			"data": s.handleRealtimeRequest(u, op, input),
		}
	case "space:join-batch":
		if s.cfg.RequireAuth {
			if spaces, ok := payload["spaces"].([]any); ok {
				for _, entry := range spaces {
					if m, ok := entry.(map[string]any); ok {
						if sid, _ := m["spaceId"].(string); sid != "" && !s.hasWorkspaceAccess(u, sid) {
							return map[string]any{
								"error": map[string]any{
									"name":    "ACTION_FORBIDDEN",
									"message": "Workspace access denied.",
								},
							}
						}
					}
				}
			}
		}
		return map[string]any{
			"data": map[string]any{
				"clientId": "go_" + randomHex(6),
				"success":  true,
			},
		}
	case "space:load-doc-timestamps":
		spaceID, _ := payload["spaceId"].(string)
		if s.cfg.RequireAuth && !s.hasWorkspaceAccess(u, spaceID) {
			return map[string]any{
				"error": map[string]any{
					"name":    "ACTION_FORBIDDEN",
					"message": "Workspace access denied.",
				},
			}
		}
		storage, err := s.getStorage(spaceID)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INTERNAL_ERROR",
					"message": err.Error(),
				},
			}
		}
		var after *time.Time
		if tsFloat, ok := payload["timestamp"].(float64); ok && tsFloat > 0 {
			t := time.UnixMilli(int64(tsFloat)).UTC()
			after = &t
		}
		clocks, err := storage.GetDocClocks(after)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INTERNAL_ERROR",
					"message": err.Error(),
				},
			}
		}
		out := make(map[string]int64, len(clocks))
		for docID, ts := range clocks {
			out[docID] = ts.UnixMilli()
		}
		return map[string]any{"data": out}
	case "space:load-doc":
		spaceID, _ := payload["spaceId"].(string)
		docID, _ := payload["docId"].(string)
		if s.cfg.RequireAuth && !s.hasWorkspaceAccess(u, spaceID) {
			return map[string]any{
				"error": map[string]any{
					"name":    "ACTION_FORBIDDEN",
					"message": "Workspace access denied.",
				},
			}
		}
		storage, err := s.getStorage(spaceID)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INTERNAL_ERROR",
					"message": err.Error(),
				},
			}
		}
		snap, _ := storage.GetDocSnapshot(docID)
		updates, _ := storage.GetDocUpdates(docID)
		if snap == nil && len(updates) == 0 {
			return map[string]any{
				"error": map[string]any{
					"name":    "DOC_NOT_FOUND",
					"message": "Doc not found",
				},
			}
		}
		var docData []byte
		var ts time.Time
		if snap != nil {
			docData = snap.Data
			ts = snap.UpdatedAt
		} else {
			docData = updates[0].Data
			ts = updates[len(updates)-1].CreatedAt
		}
		stateVec, _ := payload["stateVector"].(string)
		return map[string]any{
			"data": map[string]any{
				"missing":   base64.StdEncoding.EncodeToString(docData),
				"state":     stateVec,
				"timestamp": ts.UnixMilli(),
			},
		}
	case "space:push-doc-update":
		spaceID, _ := payload["spaceId"].(string)
		docID, _ := payload["docId"].(string)
		if s.cfg.RequireAuth && !s.hasWorkspaceAccess(u, spaceID) {
			return map[string]any{
				"error": map[string]any{
					"name":    "ACTION_FORBIDDEN",
					"message": "Workspace access denied.",
				},
			}
		}
		encodedUpdate, _ := payload["update"].(string)
		bin, err := base64.StdEncoding.DecodeString(encodedUpdate)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INVALID_UPDATE",
					"message": err.Error(),
				},
			}
		}
		storage, err := s.getStorage(spaceID)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INTERNAL_ERROR",
					"message": err.Error(),
				},
			}
		}
		ts, err := storage.PushUpdate(docID, bin)
		if err != nil {
			return map[string]any{
				"error": map[string]any{
					"name":    "INTERNAL_ERROR",
					"message": err.Error(),
				},
			}
		}
		return map[string]any{
			"data": map[string]any{
				"timestamp": ts.UnixMilli(),
			},
		}
	case "space:delete-doc":
		spaceID, _ := payload["spaceId"].(string)
		docID, _ := payload["docId"].(string)
		if s.cfg.RequireAuth && !s.hasWorkspaceAccess(u, spaceID) {
			return map[string]any{
				"error": map[string]any{
					"name":    "ACTION_FORBIDDEN",
					"message": "Workspace access denied.",
				},
			}
		}
		if storage, err := s.getStorage(spaceID); err == nil {
			_ = storage.DeleteDoc(docID)
		}
		return map[string]any{
			"data": map[string]any{"success": true},
		}
	case "space:doc-lifecycle":
		return map[string]any{
			"data": map[string]any{
				"rootUpdate": "",
				"timestamp":  time.Now().UTC().UnixMilli(),
			},
		}
	case "telemetry:batch":
		return map[string]any{
			"data": map[string]any{"accepted": true},
		}
	default:
		return map[string]any{
			"data": map[string]any{},
		}
	}
}

func (s *Server) handleRealtimeRequest(u *UserInfo, op string, input map[string]any) map[string]any {
	ownerID := "user-dev"
	ownerName := "Aurobindo Patra"
	ownerEmail := "patraabhimanyu888@gmail.com"
	ownerAvatar := ""
	emailVerified := true
	hasPassword := true
	features := []string{}
	if u != nil {
		if u.ID != "" {
			ownerID = u.ID
		}
		if u.Name != "" {
			ownerName = u.Name
		}
		if u.Email != "" {
			ownerEmail = u.Email
		}
		ownerAvatar = u.AvatarURL
		emailVerified = u.EmailVerified
		hasPassword = u.HasPassword
		if u.Features != nil {
			features = u.Features
		}
	}

	wsID, _ := input["workspaceId"].(string)

	switch op {
	case "user.profile.get":
		if u == nil {
			return map[string]any{"user": nil}
		}
		return map[string]any{
			"user": map[string]any{
				"id":            ownerID,
				"name":          ownerName,
				"email":         ownerEmail,
				"emailVerified": emailVerified,
				"hasPassword":   hasPassword,
				"avatarUrl":     ownerAvatar,
				"features":      features,
			},
		}
	case "user.settings.get":
		return map[string]any{
			"settings": map[string]any{
				"receiveInvitationEmail": false,
				"receiveMentionEmail":    false,
				"receiveCommentEmail":    false,
			},
		}
	case "notification.count.get":
		return map[string]any{"count": 0}
	case "user.quota-state.get":
		return map[string]any{
			"state": map[string]any{
				"plan":                 "Pro",
				"seatLimit":            10,
				"blobLimit":            104857600,
				"storageQuota":         10737418240,
				"usedStorageQuota":     0,
				"historyPeriodSeconds": 2592000,
				"unlimitedCopilot":     true,
			},
		}
	case "workspace.quota-state.get":
		members := s.getRealtimeMembers(wsID, ownerID, ownerName, ownerEmail, ownerAvatar)
		return map[string]any{
			"state": map[string]any{
				"plan":                    "Pro",
				"ownerUserId":             ownerID,
				"usesOwnerQuota":          true,
				"seatLimit":               10,
				"memberCount":             len(members),
				"overcapacityMemberCount": 0,
				"blobLimit":               104857600,
				"storageQuota":            10737418240,
				"usedStorageQuota":        0,
				"historyPeriodSeconds":    2592000,
				"readonly":                false,
				"readonlyReasons":         []string{},
				"unlimitedCopilot":        true,
			},
		}
	case "workspace.access.get":
		return map[string]any{
			"access": map[string]any{
				"role": "Owner",
				"permissions": map[string]bool{
					"Workspace_Read":              true,
					"Workspace_CreateDoc":         true,
					"Workspace_Delete":            true,
					"Workspace_Settings_Read":     true,
					"Workspace_Settings_Update":   true,
					"Workspace_Users_Manage":      true,
					"Workspace_Users_Read":        true,
					"Workspace_Properties_Read":   true,
					"Workspace_Properties_Update": true,
					"Workspace_Payment_Manage":    true,
					"Workspace_Sync":              true,
					"Workspace_Copilot":           true,
				},
				"team": false,
			},
		}
	case "workspace.config.get":
		return map[string]any{
			"config": map[string]any{
				"enableAi":           true,
				"enableSharing":      true,
				"enableUrlPreview":   true,
				"enableDocEmbedding": true,
			},
		}
	case "workspace.members.get":
		members := s.getRealtimeMembers(wsID, ownerID, ownerName, ownerEmail, ownerAvatar)
		return map[string]any{
			"members":     members,
			"memberCount": len(members),
		}
	case "workspace.invite-link.get":
		return map[string]any{"inviteLink": nil}
	case "doc.share-state.get":
		return map[string]any{"state": nil}
	case "doc.grants.get":
		return map[string]any{
			"totalCount": 0,
			"pageInfo": map[string]any{
				"endCursor":   nil,
				"hasNextPage": false,
			},
			"edges": []any{},
		}
	case "comment.changes.get":
		return map[string]any{
			"changes":     []any{},
			"startCursor": "",
			"endCursor":   "",
			"hasNextPage": false,
		}
	case "workspace.embedding.progress.get":
		return map[string]any{
			"total":    0,
			"embedded": 0,
		}
	case "copilot.transcript.task.get", "copilot.transcript.task.retry":
		return map[string]any{"task": nil}
	default:
		return map[string]any{}
	}
}

func (s *Server) getRealtimeMembers(wsID, ownerID, ownerName, ownerEmail, ownerAvatar string) []map[string]any {
	s.workspaceMembersMu.RLock()
	members, exists := s.workspaceMembers[wsID]
	s.workspaceMembersMu.RUnlock()
	if !exists || len(members) == 0 {
		return []map[string]any{
			{
				"id":            ownerID,
				"name":          ownerName,
				"email":         ownerEmail,
				"avatarUrl":     ownerAvatar,
				"permission":    "Owner",
				"role":          "Owner",
				"inviteId":      "mem-owner",
				"emailVerified": true,
				"status":        "Accepted",
			},
		}
	}
	res := make([]map[string]any, 0, len(members))
	for _, m := range members {
		roleTitle := "Collaborator"
		if strings.EqualFold(m.Role, "owner") {
			roleTitle = "Owner"
		} else if strings.EqualFold(m.Role, "admin") {
			roleTitle = "Admin"
		}
		res = append(res, map[string]any{
			"id":            m.UserID,
			"name":          m.Name,
			"email":         m.Email,
			"avatarUrl":     m.AvatarURL,
			"permission":    roleTitle,
			"role":          roleTitle,
			"inviteId":      m.ID,
			"emailVerified": true,
			"status":        "Accepted",
		})
	}
	return res
}
