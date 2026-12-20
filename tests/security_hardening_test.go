package tests

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filemanager/internal/handlers"
	"filemanager/internal/middleware"
	"filemanager/internal/models"
)

func TestShareUnlockRejectsForgedStaticCookie(t *testing.T) {
	st, base := setupTestEnv(t)
	defer st.Close()
	base.Config.SessionSecret = "test-hmac-secret-key-for-unit-test"

	shareHandler := handlers.NewShareHandler(base)

	user := &models.User{Username: "sec_owner", PasswordHash: "hash"}
	_ = st.CreateUser(user)

	path := filepath.Join(base.Config.StorageDir, "protected.txt")
	_ = os.WriteFile(path, []byte("Confidential payload"), 0640)
	fileItem := &models.FileItem{
		UserID:           user.ID,
		OriginalFilename: "protected.txt",
		StoredPath:       path,
		FileSize:         20,
		MimeType:         "text/plain",
		Sha256Checksum:   "abc",
	}
	_ = st.CreateFile(fileItem)

	form := url.Values{
		"item_id":   {fileItem.ID},
		"item_type": {"file"},
		"password":  {"SuperSecret!"},
		"expiry":    {"never"},
	}
	createReq := httptest.NewRequest("POST", "/items/share", strings.NewReader(form.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createReq = createReq.WithContext(context.WithValue(createReq.Context(), middleware.UserContextKey, user))
	createRR := httptest.NewRecorder()
	shareHandler.CreateShareLink(createRR, createReq)

	link, err := st.GetShareLinkByItem(fileItem.ID, models.ItemTypeFile, user.ID)
	if err != nil {
		t.Fatalf("failed to load share link: %v", err)
	}

	// Attempt bypass with static forged cookie "unlock_<token>=1"
	forgeReq := httptest.NewRequest("GET", "/share/"+link.Token, nil)
	forgeReq.SetPathValue("token", link.Token)
	forgeReq.AddCookie(&http.Cookie{Name: "unlock_" + link.Token, Value: "1"})
	forgeRR := httptest.NewRecorder()
	shareHandler.ViewSharedItem(forgeRR, forgeReq)

	if !strings.Contains(forgeRR.Body.String(), "Password Protected Link") {
		t.Fatalf("forged static cookie bypassed password protection!")
	}
	if strings.Contains(forgeRR.Body.String(), "protected.txt") {
		t.Fatalf("protected filename leaked when forged cookie was supplied!")
	}
}

func TestDangerousUploadsRejected(t *testing.T) {
	st, base := setupTestEnv(t)
	defer st.Close()

	fileHandler := handlers.NewFileHandler(base)
	user := &models.User{Username: "uploader_sec", PasswordHash: "hash"}
	_ = st.CreateUser(user)

	blockedNames := []string{"shell.php", "exploit.phtml", "drop.sh", ".htaccess", ".env", "malware.exe", "run.bat"}

	for _, name := range blockedNames {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", name, err)
		}
		_, _ = part.Write([]byte("<?php echo 'test'; ?>"))
		_ = writer.Close()

		req := httptest.NewRequest("POST", "/files/upload", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("Accept", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserContextKey, user))
		rr := httptest.NewRecorder()

		fileHandler.UploadFile(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("expected dangerous upload %q to be rejected (400), got %d (%s)", name, rr.Code, rr.Body.String())
		}
	}
}

func TestInlineSVGForcedAttachmentAndSandboxCSP(t *testing.T) {
	st, base := setupTestEnv(t)
	defer st.Close()

	fileHandler := handlers.NewFileHandler(base)
	user := &models.User{Username: "svg_user", PasswordHash: "hash"}
	_ = st.CreateUser(user)

	path := filepath.Join(base.Config.StorageDir, "vector.svg")
	_ = os.WriteFile(path, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0640)
	fileItem := &models.FileItem{
		UserID:           user.ID,
		OriginalFilename: "vector.svg",
		StoredPath:       path,
		FileSize:         46,
		MimeType:         "image/svg+xml",
		Sha256Checksum:   "svgsum",
	}
	_ = st.CreateFile(fileItem)

	req := httptest.NewRequest("GET", "/files/"+fileItem.ID+"/view", nil)
	req.SetPathValue("id", fileItem.ID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserContextKey, user))
	rr := httptest.NewRecorder()

	fileHandler.ViewFileInline(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rr.Code)
	}
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("expected sandbox CSP header, got %q", csp)
	}
	if disp := rr.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment;") {
		t.Errorf("expected SVG to force attachment disposition, got %q", disp)
	}
}

func TestPathTraversalOutsideStorageBlocked(t *testing.T) {
	st, base := setupTestEnv(t)
	defer st.Close()

	fileHandler := handlers.NewFileHandler(base)
	user := &models.User{Username: "trav_user", PasswordHash: "hash"}
	_ = st.CreateUser(user)

	fileItem := &models.FileItem{
		UserID:           user.ID,
		OriginalFilename: "passwd",
		StoredPath:       "/etc/passwd",
		FileSize:         100,
		MimeType:         "text/plain",
		Sha256Checksum:   "bad",
	}
	_ = st.CreateFile(fileItem)

	req := httptest.NewRequest("GET", "/files/"+fileItem.ID+"/download", nil)
	req.SetPathValue("id", fileItem.ID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserContextKey, user))
	rr := httptest.NewRecorder()

	fileHandler.DownloadFile(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for path outside StorageDir, got %d", rr.Code)
	}
}

func TestRateLimiterUsesXRealIPOverSpoofedXFF(t *testing.T) {
	rl := middleware.NewRateLimiter(2, 1*time.Minute)
	handler := middleware.RateLimitMiddleware(rl)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Send 3 requests with rotating fake X-Forwarded-For values but same X-Real-IP
	for i := 1; i <= 3; i++ {
		req := httptest.NewRequest("POST", "/login", nil)
		req.Header.Set("X-Real-IP", "203.0.113.42")
		req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('0'+i))+", 203.0.113.42")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		if i <= 2 && rr.Code != http.StatusOK {
			t.Fatalf("request %d should succeed, got %d", i, rr.Code)
		}
		if i == 3 && rr.Code != http.StatusTooManyRequests {
			t.Fatalf("request 3 should be rate limited (429) despite spoofed XFF, got %d", rr.Code)
		}
	}
}

func TestIsHTTPSRequestDetectsForwardedProto(t *testing.T) {
	reqHTTP := httptest.NewRequest("GET", "/", nil)
	if middleware.IsHTTPSRequest(reqHTTP) {
		t.Errorf("expected plain HTTP request to return false")
	}

	reqHTTPS := httptest.NewRequest("GET", "/", nil)
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	if !middleware.IsHTTPSRequest(reqHTTPS) {
		t.Errorf("expected X-Forwarded-Proto: https to return true")
	}
}
