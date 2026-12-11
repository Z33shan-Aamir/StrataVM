package main

import (
	"bytes"
	"encoding/json"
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
