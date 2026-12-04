package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ezeslucky/nexio/packages/backend/go-native/pkg/authsession"
	"github.com/ezeslucky/nexio/packages/backend/go-native/pkg/hashcash"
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

func TestProductionSecurityHardening(t *testing.T) {
	t.Setenv("NODE_ENV", "production")
	t.Setenv("NEXIO_JWT_SECRET", "")
	cfg := LoadConfig()
	if !cfg.Production || !cfg.RequireAuth || !cfg.CaptchaEnabled || !cfg.RateLimitEnabled {
		t.Fatalf("expected production security flags enabled, got %+v", cfg)
	}
	if cfg.JWTSecret == "" || cfg.JWTSecret == "nexio-default-development-jwt-secret-key-32b" {
		t.Fatalf("expected non-default ephemeral JWT secret in production, got %q", cfg.JWTSecret)
	}

	cfg.InternalProxySecret = "proxy-secret-test"
	cfg.CaptchaBits = 16
	srv := NewServer(cfg)
	handler := srv.Handler()

	// 1. Auth required on API routes, GraphQL (non-public), and Socket.IO
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/workspaces/ws-1/projects", ""},
		{http.MethodGet, "/api/copilot/credits", ""},
		{http.MethodGet, "/socket.io/?EIO=4&transport=polling", ""},
		{http.MethodPost, "/graphql", `{"operationName":"getWorkspaces","query":"query getWorkspaces { workspaces { id } }"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401 when unauthenticated, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Public serverConfig should include Captcha feature when enabled
	gqlReq := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"operationName":"serverConfig","query":"query serverConfig { serverConfig { features } }"}`))
	gqlReq.Header.Set("Content-Type", "application/json")
	gqlRec := httptest.NewRecorder()
	handler.ServeHTTP(gqlRec, gqlReq)
	if gqlRec.Code != http.StatusOK || !strings.Contains(gqlRec.Body.String(), `"Captcha"`) {
		t.Fatalf("expected public serverConfig with Captcha feature, got %d (%s)", gqlRec.Code, gqlRec.Body.String())
	}

	// 2. Tenant isolation on workspace endpoints
	now := time.Now().Unix()
	userAToken, _ := authsession.SignAccessToken("user-a", "sess-a", "key-1", []byte(cfg.JWTSecret), now, now+3600)
	userBToken, _ := authsession.SignAccessToken("user-b", "sess-b", "key-1", []byte(cfg.JWTSecret), now, now+3600)

	// User A creates a workspace
	createReq := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"operationName":"createWorkspace","query":"mutation createWorkspace { createWorkspace { id } }"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Authorization", "Bearer "+userAToken)
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("user A createWorkspace failed: %d (%s)", createRec.Code, createRec.Body.String())
	}
	var createOut map[string]any
	_ = json.Unmarshal(createRec.Body.Bytes(), &createOut)
	wsID := createOut["data"].(map[string]any)["createWorkspace"].(map[string]any)["id"].(string)

	// User B cannot access User A's workspace (403)
	bReq := httptest.NewRequest(http.MethodGet, "/api/workspaces/"+wsID+"/projects", nil)
	bReq.Header.Set("Authorization", "Bearer "+userBToken)
	bRec := httptest.NewRecorder()
	handler.ServeHTTP(bRec, bReq)
	if bRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-tenant workspace read, got %d", bRec.Code)
	}

	// User A can access own workspace (200)
	aReq := httptest.NewRequest(http.MethodGet, "/api/workspaces/"+wsID+"/projects", nil)
	aReq.Header.Set("Authorization", "Bearer "+userAToken)
	aRec := httptest.NewRecorder()
	handler.ServeHTTP(aRec, aReq)
	if aRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner workspace read, got %d", aRec.Code)
	}

	// Trusted NestJS proxy header grants access
	pReq := httptest.NewRequest(http.MethodGet, "/api/workspaces/"+wsID+"/projects", nil)
	pReq.Header.Set("X-Nexio-Proxy-Secret", "proxy-secret-test")
	pReq.Header.Set("X-Nexio-User-Id", "user-a")
	pRec := httptest.NewRecorder()
	handler.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for trusted proxy request, got %d", pRec.Code)
	}

	// 3. Captcha enforced on public sign-in + replay rejected
	noCapReq := httptest.NewRequest(http.MethodPost, "/api/auth/sign-in", strings.NewReader(`{"email":"a@b.com","password":"pw"}`))
	noCapRec := httptest.NewRecorder()
	handler.ServeHTTP(noCapRec, noCapReq)
	if noCapRec.Code != http.StatusBadRequest || !strings.Contains(noCapRec.Body.String(), "CAPTCHA_VERIFICATION_FAILED") {
		t.Fatalf("expected CAPTCHA_VERIFICATION_FAILED without captcha, got %d (%s)", noCapRec.Code, noCapRec.Body.String())
	}

	capGetReq := httptest.NewRequest(http.MethodGet, "/api/auth/captcha", nil)
	capGetRec := httptest.NewRecorder()
	handler.ServeHTTP(capGetRec, capGetReq)
	var capPayload struct {
		Provider  string `json:"provider"`
		Challenge string `json:"challenge"`
		Resource  string `json:"resource"`
		Bits      uint32 `json:"bits"`
	}
	_ = json.Unmarshal(capGetRec.Body.Bytes(), &capPayload)
	if capPayload.Provider != "hashcash" || capPayload.Challenge == "" || capPayload.Resource == "" {
		t.Fatalf("expected hashcash challenge payload, got %+v", capPayload)
	}
	stamp := hashcash.MintChallengeResponse(capPayload.Resource, capPayload.Bits)
	withCapReq := httptest.NewRequest(http.MethodPost, "/api/auth/sign-in", strings.NewReader(`{"email":"a@b.com","password":"pw"}`))
	withCapReq.Header.Set("x-captcha-provider", "hashcash")
	withCapReq.Header.Set("x-captcha-challenge", capPayload.Challenge)
	withCapReq.Header.Set("x-captcha-token", stamp)
	withCapRec := httptest.NewRecorder()
	handler.ServeHTTP(withCapRec, withCapReq)
	// Captcha passes; production mode blocks standalone dev login bypass with 403 rather than 400 captcha error
	if withCapRec.Code != http.StatusForbidden {
		t.Fatalf("expected captcha to pass and production sign-in bypass guard to return 403, got %d (%s)", withCapRec.Code, withCapRec.Body.String())
	}

	// 4. Dev bypasses disabled in production
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/auth/magic-link"},
		{http.MethodGet, "/oauth/login"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 in production for dev bypass %s %s, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 5. Rate limiting triggers 429 on strict auth endpoint after 20 requests
	var lastStatus int
	for i := 0; i < 25; i++ {
		rlReq := httptest.NewRequest(http.MethodPost, "/api/auth/preflight", strings.NewReader(`{"email":"test@example.com"}`))
		rlReq.RemoteAddr = "203.0.113.77:12345"
		rlRec := httptest.NewRecorder()
		handler.ServeHTTP(rlRec, rlReq)
		lastStatus = rlRec.Code
	}
	if lastStatus != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests after burst on strict auth route, got %d", lastStatus)
	}
}
