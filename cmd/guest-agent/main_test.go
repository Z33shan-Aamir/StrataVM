package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	agent, err := NewAgent(t.TempDir())
	if err != nil {
		t.Fatalf("NewAgent failed: %v", err)
	}
	srv := httptest.NewServer(agent.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestGuestAgentHealthAndExec(t *testing.T) {
	srv := newTestServer(t)

	// Health check
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}

	// Execute shell snippet writing to workspace, then read it via Python
	body, _ := json.Marshal(ExecRequest{
		Language: "sh",
		Code:     "echo 'hello strata' > greeting.txt && cat greeting.txt",
	})
	resp, err = http.Post(srv.URL+"/exec", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /exec failed: %v", err)
	}
	var execRes ExecResponse
	if err := json.NewDecoder(resp.Body).Decode(&execRes); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	resp.Body.Close()

	if execRes.ExitCode != 0 || strings.TrimSpace(execRes.Stdout) != "hello strata" {
		t.Fatalf("unexpected exec result: %+v", execRes)
	}

	// Execute timeout test (ensure process group is killed promptly)
	timeoutBody, _ := json.Marshal(ExecRequest{
		Language:  "sh",
		Code:      "sleep 10",
		TimeoutMs: 250,
	})
	resp, err = http.Post(srv.URL+"/exec", "application/json", bytes.NewReader(timeoutBody))
	if err != nil {
		t.Fatalf("POST /exec timeout failed: %v", err)
	}
	var timeoutRes ExecResponse
	_ = json.NewDecoder(resp.Body).Decode(&timeoutRes)
	resp.Body.Close()

	if !timeoutRes.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", timeoutRes)
	}
}

func TestGuestAgentFilesAndTraversalProtection(t *testing.T) {
	srv := newTestServer(t)

	// Write a nested file
	wBody, _ := json.Marshal(WriteFileRequest{
		Path:    "sub/data.json",
		Content: `{"ok":true}`,
	})
	resp, err := http.Post(srv.URL+"/files", "application/json", bytes.NewReader(wBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /files failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Read it back
	resp, err = http.Get(srv.URL + "/files/content?path=sub/data.json")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /files/content failed: %v", err)
	}
	var fileRes FileContentResponse
	_ = json.NewDecoder(resp.Body).Decode(&fileRes)
	resp.Body.Close()
	if fileRes.Content != `{"ok":true}` {
		t.Fatalf("expected file content, got %+v", fileRes)
	}

	// Path traversal attempt like "../../etc/passwd" gets normalized safely inside workspace
	resp, err = http.Get(srv.URL + "/files/content?path=../../etc/passwd")
	if err != nil {
		t.Fatalf("GET traversal failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 inside jailed workspace, got %d", resp.StatusCode)
	}
}

func TestGuestAgentBackgroundServiceLifecycle(t *testing.T) {
	srv := newTestServer(t)

	// Reserve a free ephemeral port on localhost
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port failed: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	// Start a persistent Python HTTP server
	pyServer := fmt.Sprintf(`
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"hello-from-service")
    def log_message(self, *args): pass
HTTPServer(("127.0.0.1", %d), H).serve_forever()
`, port)

	body, _ := json.Marshal(StartServiceRequest{
		Name:     "demo-web",
		Port:     port,
		Language: "python",
		Code:     pyServer,
	})
	resp, err := http.Post(srv.URL+"/services", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /services failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("expected 200 OK starting service, got %d: %s", resp.StatusCode, string(raw))
	}
	var svcInfo ServiceInfo
	_ = json.NewDecoder(resp.Body).Decode(&svcInfo)
	resp.Body.Close()

	if svcInfo.Name != "demo-web" || svcInfo.Port != port || svcInfo.Status != "running" {
		t.Fatalf("unexpected service info: %+v", svcInfo)
	}

	// Ensure the server is actually reachable after POST /services returned
	appResp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatalf("could not reach background web server: %v", err)
	}
	appBody, _ := io.ReadAll(appResp.Body)
	appResp.Body.Close()
	if string(appBody) != "hello-from-service" {
		t.Fatalf("unexpected service response: %q", string(appBody))
	}

	// Stop the service cleanly
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/services?name=demo-web", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /services failed: resp=%v err=%v", delResp, err)
	}
	delResp.Body.Close()
}

func TestGuestAgentPolyglotNodeAndGoExec(t *testing.T) {
	srv := newTestServer(t)

	// Node.js execution
	nodeBody, _ := json.Marshal(ExecRequest{
		Language: "node",
		Code:     `console.log("node:" + (21 * 2))`,
	})
	resp, err := http.Post(srv.URL+"/exec", "application/json", bytes.NewReader(nodeBody))
	if err != nil {
		t.Fatalf("POST /exec node failed: %v", err)
	}
	var nodeRes ExecResponse
	_ = json.NewDecoder(resp.Body).Decode(&nodeRes)
	resp.Body.Close()
	if nodeRes.ExitCode != 0 || strings.TrimSpace(nodeRes.Stdout) != "node:42" {
		t.Fatalf("unexpected node exec result: %+v", nodeRes)
	}

	// Go compiled execution
	goBody, _ := json.Marshal(ExecRequest{
		Language:  "go",
		Code:      "package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"go:ok\") }\n",
		TimeoutMs: 20000,
	})
	resp, err = http.Post(srv.URL+"/exec", "application/json", bytes.NewReader(goBody))
	if err != nil {
		t.Fatalf("POST /exec go failed: %v", err)
	}
	var goRes ExecResponse
	_ = json.NewDecoder(resp.Body).Decode(&goRes)
	resp.Body.Close()
	if goRes.ExitCode != 0 || strings.TrimSpace(goRes.Stdout) != "go:ok" {
		t.Fatalf("unexpected go exec result: %+v", goRes)
	}
}

func TestLoopbackProxy(t *testing.T) {
	agentSrv := newTestServer(t)
	defer agentSrv.Close()

	// Spin up a loopback-only HTTP server on 127.0.0.1:<ephemeral>
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	localSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprintf(w, "path=%s q=%s", r.URL.Path, r.URL.RawQuery)
		}),
	}
	go func() { _ = localSrv.Serve(ln) }()
	defer localSrv.Close()

	// Blocked guest-agent port 8080 must return 400
	resp8080, err := http.Get(agentSrv.URL + "/proxy/8080/")
	if err != nil {
		t.Fatalf("proxy 8080 request failed: %v", err)
	}
	resp8080.Body.Close()
	if resp8080.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for blocked port 8080, got %d", resp8080.StatusCode)
	}

	// Valid loopback server proxy must succeed and strip X-Frame-Options
	resp, err := http.Get(fmt.Sprintf("%s/proxy/%d/api/info?v=1", agentSrv.URL, port))
	if err != nil {
		t.Fatalf("proxy request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(body))
	}
	if string(body) != "path=/api/info q=v=1" {
		t.Fatalf("unexpected proxied body: %q", string(body))
	}
	if resp.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("expected X-Frame-Options stripped, got %q", resp.Header.Get("X-Frame-Options"))
	}
}

func makeTarGz(t *testing.T, entries []struct {
	name     string
	body     string
	typeflag byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
		}
		if tf == tar.TypeSymlink {
			hdr.Size = 0
			hdr.Linkname = e.body
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar write: %v", err)
			}
		}
	}
	_ = tw.Close()
	_ = gzw.Close()
	return buf.Bytes()
}

func TestWorkspaceImportExportAndTraversalProtection(t *testing.T) {
	srv := newTestServer(t)
	defer srv.Close()

	// 1. Reject path traversal archive
	badTraversal := makeTarGz(t, []struct {
		name     string
		body     string
		typeflag byte
	}{
		{name: "../escape.txt", body: "pwned"},
	})
	resp, err := http.Post(srv.URL+"/workspace/import", "application/gzip", bytes.NewReader(badTraversal))
	if err != nil {
		t.Fatalf("import traversal request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal archive, got %d", resp.StatusCode)
	}

	// 2. Reject symlink archive
	badSym := makeTarGz(t, []struct {
		name     string
		body     string
		typeflag byte
	}{
		{name: "link", body: "/etc/passwd", typeflag: tar.TypeSymlink},
	})
	resp, err = http.Post(srv.URL+"/workspace/import", "application/gzip", bytes.NewReader(badSym))
	if err != nil {
		t.Fatalf("import symlink request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlink archive, got %d", resp.StatusCode)
	}

	// 3. Valid import + export round-trip
	good := makeTarGz(t, []struct {
		name     string
		body     string
		typeflag byte
	}{
		{name: "src/app.py", body: "print('hello safe harness')\n"},
		{name: "README.md", body: "# Demo\n"},
	})
	resp, err = http.Post(srv.URL+"/workspace/import", "application/gzip", bytes.NewReader(good))
	if err != nil {
		t.Fatalf("valid import request: %v", err)
	}
	var importRes struct {
		ImportedFiles int `json:"imported_files"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&importRes)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || importRes.ImportedFiles != 2 {
		t.Fatalf("unexpected import result: status=%d res=%+v", resp.StatusCode, importRes)
	}

	// Export workspace and verify both files are inside
	expResp, err := http.Get(srv.URL + "/workspace/export")
	if err != nil {
		t.Fatalf("export request: %v", err)
	}
	defer expResp.Body.Close()
	if expResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on export, got %d", expResp.StatusCode)
	}
	gzr, err := gzip.NewReader(expResp.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	got := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			got[h.Name] = string(b)
		}
	}
	if got["src/app.py"] != "print('hello safe harness')\n" || got["README.md"] != "# Demo\n" {
		t.Fatalf("unexpected exported contents: %+v", got)
	}
}
