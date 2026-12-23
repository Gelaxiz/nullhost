package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nullhost/internal/auth"
	"nullhost/internal/config"
	"nullhost/internal/database"
)

func setupTestServer(t *testing.T) (*Server, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "nullhost-handler-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	dbPath := filepath.Join(tmpDir, "test.db")
	db, err := database.OpenDB(dbPath)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to open test db: %v", err)
	}

	uploadDir := filepath.Join(tmpDir, "uploads")
	os.MkdirAll(uploadDir, 0755)

	cfg := &config.Config{
		Host:            "127.0.0.1",
		Port:            "5005",
		SiteDomain:      "127.0.0.1:5005",
		BaseURL:         "http://127.0.0.1:5005",
		SecretKey:       "test-secret-key-1234567890",
		AdminPassword:   "test-admin-password",
		AdminTOTPSecret: "JBSWY3DPEHPK3PXP",
		UploadFolder:    uploadDir,
		DBPath:          dbPath,
	}

	srv := NewServer(cfg, db)

	cleanup := func() {
		db.Close()
		os.RemoveAll(tmpDir)
	}

	return srv, cleanup
}

func TestHandlers_APIVersion(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	rec := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}

	if res["version"] != "1.2.0" {
		t.Errorf("expected version 1.2.0, got %v", res["version"])
	}
}

func TestHandlers_CheckID(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// 1. Available custom ID
	req := httptest.NewRequest(http.MethodGet, "/api/check_id/my-test-id", nil)
	rec := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec, req)

	var res map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res["status"] != "available" || res["available"] != true {
		t.Errorf("expected available, got %v", res)
	}

	// 2. Reserved ID
	req2 := httptest.NewRequest(http.MethodGet, "/api/check_id/admin", nil)
	rec2 := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec2, req2)
	_ = json.Unmarshal(rec2.Body.Bytes(), &res)
	if res["status"] != "reserved" || res["available"] != false {
		t.Errorf("expected reserved, got %v", res)
	}
}

func TestHandlers_UploadAndDownload(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// Multipart upload
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", "hello.txt")
	if err != nil {
		t.Fatalf("failed to create form file: %v", err)
	}
	_, _ = io.WriteString(part, "Hello Nullhost Go!")
	_ = writer.WriteField("custom_id", "myhello")
	_ = writer.Close()

	uploadReq := httptest.NewRequest(http.MethodPost, "/upload", &body)
	uploadReq.Header.Set("Content-Type", writer.FormDataContentType())
	uploadRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(uploadRec, uploadReq)

	if uploadRec.Code != http.StatusOK {
		t.Fatalf("upload failed with %d: %s", uploadRec.Code, uploadRec.Body.String())
	}

	var upRes map[string]any
	if err := json.Unmarshal(uploadRec.Body.Bytes(), &upRes); err != nil {
		t.Fatalf("failed to parse upload response: %v", err)
	}
	if upRes["id"] != "myhello" {
		t.Errorf("expected id myhello, got %v", upRes["id"])
	}

	// Raw download
	dlReq := httptest.NewRequest(http.MethodGet, "/raw/myhello/hello.txt", nil)
	dlRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(dlRec, dlReq)

	if dlRec.Code != http.StatusOK {
		t.Fatalf("download failed with %d", dlRec.Code)
	}
	if dlRec.Body.String() != "Hello Nullhost Go!" {
		t.Errorf("expected 'Hello Nullhost Go!', got %q", dlRec.Body.String())
	}
}

func TestHandlers_AdminAuthAndDashboard(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// Compute TOTP code
	totpCode, err := auth.GenerateTOTP(srv.Config.AdminTOTPSecret, time.Now().Unix(), 6)
	if err != nil {
		t.Fatalf("failed to generate totp: %v", err)
	}

	form := fmt.Sprintf("password=test-admin-password&totp_code=%s", totpCode)
	loginReq := httptest.NewRequest(http.MethodPost, "/admin", strings.NewReader(form))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(loginRec, loginReq)

	if loginRec.Code != http.StatusOK && loginRec.Code != http.StatusFound {
		t.Fatalf("admin login failed with %d: %s", loginRec.Code, loginRec.Body.String())
	}

	// Capture session cookie
	cookies := loginRec.Result().Cookies()
	var sessCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "nullhost_session" {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil {
		t.Fatalf("missing nullhost_session cookie after admin login")
	}

	// Query dashboard
	dashReq := httptest.NewRequest(http.MethodGet, "/admin_dashboard?format=json", nil)
	dashReq.AddCookie(sessCookie)
	dashRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(dashRec, dashReq)

	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard failed with %d: %s", dashRec.Code, dashRec.Body.String())
	}

	var dashRes map[string]any
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashRes); err != nil {
		t.Fatalf("failed to parse dashboard json: %v", err)
	}
	if dashRes["status"] != "ok" {
		t.Errorf("expected status ok, got %v", dashRes["status"])
	}
}

func TestHandlers_AccountLifecycleAndNuke(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// 1. Create 16-digit account
	createReq := httptest.NewRequest(http.MethodPost, "/account/create", strings.NewReader("digits=16"))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(createRec, createReq)

	if createRec.Code != http.StatusOK {
		t.Fatalf("account create failed with %d", createRec.Code)
	}

	var accRes map[string]any
	_ = json.Unmarshal(createRec.Body.Bytes(), &accRes)
	accID := accRes["account_id"].(string)
	if len(accID) != 16 {
		t.Errorf("expected 16-digit account id, got %q", accID)
	}

	// Capture session cookie
	var sessCookie *http.Cookie
	for _, c := range createRec.Result().Cookies() {
		if c.Name == "nullhost_session" {
			sessCookie = c
			break
		}
	}

	// 2. Upload an item under this account
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("file", "doc.txt")
	_, _ = io.WriteString(part, "Important user document")
	_ = writer.WriteField("custom_id", "my-account-doc")
	_ = writer.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/upload", &body)
	upReq.Header.Set("Content-Type", writer.FormDataContentType())
	upReq.AddCookie(sessCookie)
	upRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(upRec, upReq)

	if upRec.Code != http.StatusOK {
		t.Fatalf("upload failed: %s", upRec.Body.String())
	}

	// 3. Nuke account
	nukeReq := httptest.NewRequest(http.MethodPost, "/account/nuke", strings.NewReader("confirmation=NUKE"))
	nukeReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	nukeReq.AddCookie(sessCookie)
	nukeRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(nukeRec, nukeReq)

	if nukeRec.Code != http.StatusOK {
		t.Fatalf("nuke failed with %d: %s", nukeRec.Code, nukeRec.Body.String())
	}

	// 4. Verify item is gone and permanently retired
	isRetired, err := srv.DB.IsRetired(nukeReq.Context(), "my-account-doc")
	if err != nil || !isRetired {
		t.Errorf("expected nuked item ID to be permanently retired")
	}

	// 5. Verify downloading returns 404 retired
	dlReq := httptest.NewRequest(http.MethodGet, "/raw/my-account-doc/doc.txt", nil)
	dlRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusNotFound {
		t.Errorf("expected 404 on nuked item, got %d", dlRec.Code)
	}
}

func TestHandlers_SearchAndAdminLogout(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// 1. GET /admin/logout -> 302 to /admin
	req := httptest.NewRequest(http.MethodGet, "/admin/logout", nil)
	rec := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin" {
		t.Errorf("expected 302 to /admin on logout, got %d, loc=%s", rec.Code, rec.Header().Get("Location"))
	}

	// 2. POST /admin/logout -> 302 to /admin
	req2 := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	rec2 := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusFound || rec2.Header().Get("Location") != "/admin" {
		t.Errorf("expected 302 to /admin on logout POST, got %d, loc=%s", rec2.Code, rec2.Header().Get("Location"))
	}

	// 3. GET /search?id=!admin -> 302 to /admin
	reqSearchAdmin := httptest.NewRequest(http.MethodGet, "/search?id=!admin", nil)
	recSearchAdmin := httptest.NewRecorder()
	srv.Router.ServeHTTP(recSearchAdmin, reqSearchAdmin)
	if recSearchAdmin.Code != http.StatusFound || recSearchAdmin.Header().Get("Location") != "/admin" {
		t.Errorf("expected 302 to /admin, got %d, loc=%s", recSearchAdmin.Code, recSearchAdmin.Header().Get("Location"))
	}

	// 4. GET /search?id=test1234 -> 302 to /v/test1234
	reqSearchItem := httptest.NewRequest(http.MethodGet, "/search?id=test1234", nil)
	recSearchItem := httptest.NewRecorder()
	srv.Router.ServeHTTP(recSearchItem, reqSearchItem)
	if recSearchItem.Code != http.StatusFound || recSearchItem.Header().Get("Location") != "/v/test1234" {
		t.Errorf("expected 302 to /v/test1234, got %d, loc=%s", recSearchItem.Code, recSearchItem.Header().Get("Location"))
	}
}

func TestHandlers_CollectionsAndQREndpoints(t *testing.T) {
	srv, cleanup := setupTestServer(t)
	defer cleanup()

	// 1. POST /collections/init_batch
	initReq := httptest.NewRequest(http.MethodPost, "/collections/init_batch", strings.NewReader("name=TestBatch&custom_id=mybatch"))
	initReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	initRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on init_batch, got %d: %s", initRec.Code, initRec.Body.String())
	}

	var batchRes map[string]any
	_ = json.Unmarshal(initRec.Body.Bytes(), &batchRes)
	if batchRes["id"] != "mybatch" {
		t.Errorf("expected id mybatch, got %v", batchRes["id"])
	}

	// 2. GET /c/mybatch/qr.png
	qrReq := httptest.NewRequest(http.MethodGet, "/c/mybatch/qr.png", nil)
	qrRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(qrRec, qrReq)
	if qrRec.Code != http.StatusOK || qrRec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("expected 200 image/png for collection QR, got %d, ct=%s", qrRec.Code, qrRec.Header().Get("Content-Type"))
	}

	// 3. GET /api/mobile/public
	pubReq := httptest.NewRequest(http.MethodGet, "/api/mobile/public", nil)
	pubRec := httptest.NewRecorder()
	srv.Router.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK {
		t.Errorf("expected 200 for /api/mobile/public, got %d", pubRec.Code)
	}
}
