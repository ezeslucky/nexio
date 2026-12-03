package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func execGraphQL(t *testing.T, srv *Server, body map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal graphql request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleGraphQL(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal graphql response: %v", err)
	}
	return out
}

func TestGraphQLCloudWorkspaceLifecycle(t *testing.T) {
	srv := NewServer(Config{JWTSecret: "test-secret"})

	createdResp := execGraphQL(t, srv, map[string]any{
		"operationName": "createWorkspace",
		"query":         "mutation createWorkspace { createWorkspace { id public createdAt } }",
		"variables":     map[string]any{},
	})
	data := createdResp["data"].(map[string]any)
	created := data["createWorkspace"].(map[string]any)
	newID, _ := created["id"].(string)
	if newID == "" {
		t.Fatalf("expected non-empty created workspace id, got %+v", created)
	}
	if _, hasSingular := data["workspace"]; hasSingular {
		t.Fatalf("did not expect singular workspace payload on createWorkspace mutation")
	}

	listedResp := execGraphQL(t, srv, map[string]any{
		"operationName": "getWorkspaces",
		"query":         "query getWorkspaces { workspaces { id initialized team owner { id } } }",
		"variables":     map[string]any{},
	})
	workspaces := listedResp["data"].(map[string]any)["workspaces"].([]any)
	found := false
	for _, entry := range workspaces {
		ws := entry.(map[string]any)
		if ws["id"] == newID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("created workspace %q missing from getWorkspaces: %+v", newID, workspaces)
	}

	delResp := execGraphQL(t, srv, map[string]any{
		"operationName": "deleteWorkspace",
		"query":         "mutation deleteWorkspace($id: String!) { deleteWorkspace(id: $id) }",
		"variables":     map[string]any{"id": newID},
	})
	if delResp["data"].(map[string]any)["deleteWorkspace"] != true {
		t.Fatalf("expected deleteWorkspace=true, got %+v", delResp)
	}

	afterResp := execGraphQL(t, srv, map[string]any{
		"operationName": "getWorkspaces",
		"query":         "query getWorkspaces { workspaces { id } }",
		"variables":     map[string]any{},
	})
	for _, entry := range afterResp["data"].(map[string]any)["workspaces"].([]any) {
		if entry.(map[string]any)["id"] == newID {
			t.Fatalf("deleted workspace %q still present in getWorkspaces", newID)
		}
	}

	calResp := execGraphQL(t, srv, map[string]any{
		"operationName": "workspaceCalendars",
		"query":         "query workspaceCalendars($workspaceId: String!) { workspace(id: $workspaceId) { calendars { id } } }",
		"variables":     map[string]any{"workspaceId": "CBdG2zZTBOsRKKI03pxDm"},
	})
	wsData := calResp["data"].(map[string]any)["workspace"].(map[string]any)
	if _, ok := wsData["calendars"].([]any); !ok {
		t.Fatalf("expected workspace.calendars slice, got %+v", wsData["calendars"])
	}

	accountsResp := execGraphQL(t, srv, map[string]any{
		"operationName": "calendarAccounts",
		"query":         "query calendarAccounts { currentUser { calendarAccounts { id } } }",
		"variables":     map[string]any{},
	})
	userData := accountsResp["data"].(map[string]any)["currentUser"].(map[string]any)
	if _, ok := userData["calendarAccounts"].([]any); !ok {
		t.Fatalf("expected currentUser.calendarAccounts slice, got %+v", userData["calendarAccounts"])
	}
}

func TestSocketIORealtimeAndDocSync(t *testing.T) {
	srv := NewServer(Config{JWTSecret: "test-secret"})
	ts := httptest.NewServer(loggingMiddleware(corsMiddleware(srv.mux)))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/socket.io/?EIO=4&transport=websocket"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial socket.io ws: %v", err)
	}
	defer conn.Close()

	_, openMsg, err := conn.ReadMessage()
	if err != nil || !strings.HasPrefix(string(openMsg), "0{") {
		t.Fatalf("expected engine.io open packet, got %q (err=%v)", string(openMsg), err)
	}

	if err := conn.WriteMessage(websocket.TextMessage, []byte("40")); err != nil {
		t.Fatalf("send 40: %v", err)
	}
	_, connectAck, err := conn.ReadMessage()
	if err != nil || !strings.HasPrefix(string(connectAck), "40{") {
		t.Fatalf("expected socket.io connect ack, got %q (err=%v)", string(connectAck), err)
	}

	// 1. workspace.quota-state.get
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`420["realtime:request",{"op":"workspace.quota-state.get","input":{"workspaceId":"CBdG2zZTBOsRKKI03pxDm"}}]`)); err != nil {
		t.Fatalf("send realtime request: %v", err)
	}
	_, quotaAck, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read quota ack: %v", err)
	}
	if !strings.HasPrefix(string(quotaAck), "430[") || !strings.Contains(string(quotaAck), `"plan":"Pro"`) {
		t.Fatalf("unexpected quota ack: %s", string(quotaAck))
	}

	// 2. space:join-batch
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`421["space:join-batch",{"spaces":[{"spaceType":"workspace","spaceId":"ws-sync-test","docId":"doc-1"}],"clientVersion":"0.27.5"}]`)); err != nil {
		t.Fatalf("send join batch: %v", err)
	}
	_, joinAck, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(joinAck), `"success":true`) {
		t.Fatalf("unexpected join ack: %q (err=%v)", string(joinAck), err)
	}

	// 3. space:push-doc-update + space:load-doc-timestamps + space:load-doc
	emptyDocB64 := base64.StdEncoding.EncodeToString([]byte{0, 0})
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`422["space:push-doc-update",{"spaceType":"workspace","spaceId":"ws-sync-test","docId":"doc-1","update":"`+emptyDocB64+`"}]`)); err != nil {
		t.Fatalf("send push update: %v", err)
	}
	_, pushAck, err := conn.ReadMessage()
	if err != nil || !strings.HasPrefix(string(pushAck), "432[") || !strings.Contains(string(pushAck), `"timestamp":`) {
		t.Fatalf("unexpected push ack: %q (err=%v)", string(pushAck), err)
	}

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`423["space:load-doc",{"spaceType":"workspace","spaceId":"ws-sync-test","docId":"doc-1"}]`)); err != nil {
		t.Fatalf("send load doc: %v", err)
	}
	_, loadAck, err := conn.ReadMessage()
	if err != nil || !strings.HasPrefix(string(loadAck), "433[") || !strings.Contains(string(loadAck), `"missing":"`+emptyDocB64+`"`) {
		t.Fatalf("unexpected load doc ack: %q (err=%v)", string(loadAck), err)
	}
}
