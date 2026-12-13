package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
)

type mockSandboxService struct {
	mu    sync.Mutex
	items map[string]sandbox.SandboxInfo
}

func newMockService() *mockSandboxService {
	return &mockSandboxService{items: make(map[string]sandbox.SandboxInfo)}
}

func (m *mockSandboxService) Health() sandbox.HealthStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return sandbox.HealthStatus{
		Status:          "ok",
		ActiveSandboxes: len(m.items),
		MaxSandboxes:    10,
		KVMAvailable:    true,
		RootFSReady:     true,
		KernelReady:     true,
	}
}

func (m *mockSandboxService) Create(_ context.Context, req sandbox.CreateRequest) (*sandbox.SandboxInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	allow := true
	if req.AllowInternet != nil {
		allow = *req.AllowInternet
	}
	tenant := req.TenantID
	if tenant == "" {
		tenant = "default"
	}
	id := fmt.Sprintf("sb-test%02d", len(m.items)+1)
	info := sandbox.SandboxInfo{
		ID:            id,
		Name:          id,
		TenantID:      tenant,
		Status:        "running",
		IPAddress:     "172.16.0.2",
		AllowInternet: allow,
		BootTimeMs:    172,
		CPU:           1,
		MemoryMB:      256,
		CreatedAt:     time.Now().UTC(),
	}
	m.items[id] = info
	return &info, nil
}

func (m *mockSandboxService) Get(id string) (*sandbox.SandboxInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.items[id]
	if !ok {
		return nil, sandbox.ErrSandboxNotFound
	}
	return &info, nil
}

func (m *mockSandboxService) SandboxIP(id string) (string, error) {
	info, err := m.Get(id)
	if err != nil {
		return "", err
	}
	return info.IPAddress, nil
}

func (m *mockSandboxService) List(tenantID string) []sandbox.SandboxInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]sandbox.SandboxInfo, 0, len(m.items))
	for _, v := range m.items {
		if tenantID == "" || v.TenantID == tenantID {
			out = append(out, v)
		}
	}
	return out
}

func (m *mockSandboxService) Exec(_ context.Context, id string, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return &sandbox.ExecResult{
		Stdout:     "executed:" + req.Code,
		ExitCode:   0,
		DurationMs: 12,
	}, nil
}

func (m *mockSandboxService) RunOnce(_ context.Context, req sandbox.RunOnceRequest) (*sandbox.RunOnceResult, error) {
	return &sandbox.RunOnceResult{
		SandboxID:  "sb-ephemeral",
		BootTimeMs: 165,
		Stdout:     "oneshot:" + req.Code,
		ExitCode:   0,
		DurationMs: 9,
	}, nil
}

func (m *mockSandboxService) SetInternet(id string, allow bool) (*sandbox.SandboxInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.items[id]
	if !ok {
		return nil, sandbox.ErrSandboxNotFound
	}
	info.AllowInternet = allow
	m.items[id] = info
	return &info, nil
}

func (m *mockSandboxService) ListFiles(_ context.Context, id string) ([]sandbox.FileEntry, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return []sandbox.FileEntry{{Path: "main.py", Size: 42}}, nil
}

func (m *mockSandboxService) ReadFile(_ context.Context, id, relPath string) (*sandbox.FileContent, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return &sandbox.FileContent{Path: relPath, Content: "print(42)", Size: 9}, nil
}

func (m *mockSandboxService) WriteFile(_ context.Context, id string, _ sandbox.WriteFileRequest) error {
	_, err := m.Get(id)
	return err
}

func (m *mockSandboxService) DeleteFile(_ context.Context, id, _ string) error {
	_, err := m.Get(id)
	return err
}

func (m *mockSandboxService) StartService(_ context.Context, id string, req sandbox.StartServiceRequest) (*sandbox.ServiceInfo, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return &sandbox.ServiceInfo{
		Name:       req.Name,
		Port:       req.Port,
		PID:        1234,
		Status:     "running",
		PreviewURL: fmt.Sprintf("/preview/%s/%d/", id, req.Port),
	}, nil
}

func (m *mockSandboxService) ListServices(_ context.Context, id string) ([]sandbox.ServiceInfo, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return []sandbox.ServiceInfo{{Name: "webapp", Port: 3000, Status: "running", PreviewURL: fmt.Sprintf("/preview/%s/3000/", id)}}, nil
}

func (m *mockSandboxService) StopService(_ context.Context, id, _ string) error {
	_, err := m.Get(id)
	return err
}

func (m *mockSandboxService) ExportWorkspace(_ context.Context, id string) ([]byte, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return []byte("fake-tar-gz"), nil
}

func (m *mockSandboxService) ImportWorkspace(_ context.Context, id string, r io.Reader) (*sandbox.ImportResult, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	b, _ := io.ReadAll(r)
	return &sandbox.ImportResult{ImportedFiles: 2, Bytes: int64(len(b))}, nil
}

func (m *mockSandboxService) SubscribeEvents() (<-chan sandbox.EngineEvent, func()) {
	ch := make(chan sandbox.EngineEvent, 4)
	return ch, func() {}
}

func (m *mockSandboxService) Destroy(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[id]; !ok {
		return sandbox.ErrSandboxNotFound
	}
	delete(m.items, id)
	return nil
}

func (m *mockSandboxService) DestroyAll() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.items)
	m.items = make(map[string]sandbox.SandboxInfo)
	return n
}

func (m *mockSandboxService) Shutdown() error { return nil }

func TestFiberServerLifecycleAndImmutableParams(t *testing.T) {
	mock := newMockService()
	srv := NewServer(mock, true)
	app := srv.App()

	// 1. Create sandbox with long Firebase-style Tenant ID via header
	firebaseUID := "k9xP2mQ7vL4nR8wT1yB5cF3jH6zA" // 28 chars (> 15-char Linux IFNAMSIZ)
	req := httptest.NewRequest(http.MethodPost, "/api/sandboxes", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", firebaseUID)
	resp, err := app.Test(req, -1)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/sandboxes failed: status=%v err=%v", resp, err)
	}
	var created sandbox.SandboxInfo
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()

	if created.TenantID != firebaseUID || !created.AllowInternet {
		t.Fatalf("unexpected sandbox info: %+v", created)
	}

	// 2. Exec inside sandbox
	execReq := httptest.NewRequest(http.MethodPost, "/api/sandboxes/"+created.ID+"/exec",
		bytes.NewReader([]byte(`{"language":"python","code":"print(1+1)"}`)))
	execReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(execReq, -1)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /exec failed: status=%v err=%v", resp, err)
	}
	var execRes sandbox.ExecResult
	_ = json.NewDecoder(resp.Body).Decode(&execRes)
	resp.Body.Close()
	if execRes.Stdout != "executed:print(1+1)" {
		t.Fatalf("unexpected exec stdout: %q", execRes.Stdout)
	}

	// 3. Toggle internet off
	toggleReq := httptest.NewRequest(http.MethodPost, "/api/sandboxes/"+created.ID+"/internet",
		bytes.NewReader([]byte(`{"allow_internet":false}`)))
	toggleReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(toggleReq, -1)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /internet failed: status=%v err=%v", resp, err)
	}
	var toggled sandbox.SandboxInfo
	_ = json.NewDecoder(resp.Body).Decode(&toggled)
	resp.Body.Close()
	if toggled.AllowInternet {
		t.Fatal("expected AllowInternet=false after toggle")
	}

	// 4. File download endpoint sets attachment header
	dlReq := httptest.NewRequest(http.MethodGet, "/api/sandboxes/"+created.ID+"/files/download?path=chart.svg", nil)
	resp, err = app.Test(dlReq, -1)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /files/download failed: resp=%v err=%v", resp, err)
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), `filename="chart.svg"`) {
		t.Fatalf("expected attachment filename header, got %q", resp.Header.Get("Content-Disposition"))
	}
	if resp.Header.Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("expected image/svg+xml content type, got %q", resp.Header.Get("Content-Type"))
	}
	dlBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(dlBody) != "print(42)" {
		t.Fatalf("unexpected download body: %q", string(dlBody))
	}

	// 5. Start service & verify preview blocks port 8080 (guest-agent)
	svcReq := httptest.NewRequest(http.MethodPost, "/api/sandboxes/"+created.ID+"/services",
		bytes.NewReader([]byte(`{"name":"webapp","port":3000,"language":"python","code":"print(1)"}`)))
	svcReq.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(svcReq, -1)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /services failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	blockedPreview := httptest.NewRequest(http.MethodGet, "/preview/"+created.ID+"/8080/", nil)
	resp, err = app.Test(blockedPreview, -1)
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking guest-agent port 8080, got %v", resp)
	}
	resp.Body.Close()

	// 6. Delete sandbox and verify 404 afterwards
	delReq := httptest.NewRequest(http.MethodDelete, "/api/sandboxes/"+created.ID, nil)
	resp, err = app.Test(delReq, -1)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /sandboxes/:id failed: %v", err)
	}
	resp.Body.Close()

	getReq := httptest.NewRequest(http.MethodGet, "/api/sandboxes/"+created.ID, nil)
	resp, err = app.Test(getReq, -1)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %v", resp)
	}
	resp.Body.Close()

	// 7. Verify CORS preflight OPTIONS and headers
	optReq := httptest.NewRequest(http.MethodOptions, "/api/sandboxes", nil)
	optReq.Header.Set("Origin", "http://localhost:5173")
	optReq.Header.Set("Access-Control-Request-Method", "POST")
	optReq.Header.Set("Access-Control-Request-Headers", "content-type,x-tenant-id")
	optReq.Header.Set("Access-Control-Request-Private-Network", "true")
	resp, err = app.Test(optReq, -1)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS preflight failed: status=%v err=%v", resp, err)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected Access-Control-Allow-Origin=*, got %q", resp.Header.Get("Access-Control-Allow-Origin"))
	}
	if resp.Header.Get("Access-Control-Allow-Private-Network") != "true" {
		t.Fatalf("expected Access-Control-Allow-Private-Network=true, got %q", resp.Header.Get("Access-Control-Allow-Private-Network"))
	}
	resp.Body.Close()
}
