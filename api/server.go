package api

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
	"github.com/gofiber/contrib/websocket"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/proxy"
	"github.com/gofiber/fiber/v2/middleware/recover"
)

type Server struct {
	app *fiber.App
	svc sandbox.Service
}

func NewServer(svc sandbox.Service, quiet bool) *Server {
	app := fiber.New(fiber.Config{
		AppName:               "StrataVM Sandbox Engine",
		Immutable:             true, // prevent fasthttp buffer reuse from mutating params/queries
		ReadTimeout:           70 * time.Second,
		WriteTimeout:          70 * time.Second,
		BodyLimit:             32 * 1024 * 1024,
		DisableStartupMessage: quiet,
	})

	app.Use(recover.New())
	app.Use(func(c *fiber.Ctx) error {
		// Support Chrome/Edge Private Network Access preflights when accessing localhost:8090
		if c.Get("Access-Control-Request-Private-Network") == "true" {
			c.Set("Access-Control-Allow-Private-Network", "true")
		}
		return c.Next()
	})
	app.Use(cors.New(cors.Config{
		AllowOrigins: "*",
		AllowHeaders: "", // empty => Fiber echoes all requested Access-Control-Request-Headers
		AllowMethods: "GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS",
		MaxAge:       86400,
	}))

	s := &Server{app: app, svc: svc}
	s.registerRoutes()
	return s
}

func (s *Server) App() *fiber.App {
	return s.app
}

func (s *Server) Listen(addr string) error {
	return s.app.Listen(addr)
}

func (s *Server) Shutdown() error {
	return s.app.ShutdownWithTimeout(5 * time.Second)
}

func respondError(c *fiber.Ctx, err error) error {
	status := fiber.StatusInternalServerError
	switch {
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		status = fiber.StatusNotFound
	case errors.Is(err, sandbox.ErrCapacityReached):
		status = fiber.StatusTooManyRequests
	}
	return c.Status(status).JSON(fiber.Map{
		"error": err.Error(),
	})
}

func (s *Server) registerRoutes() {
	apiGroup := s.app.Group("/api")

	apiGroup.Get("/health", func(c *fiber.Ctx) error {
		return c.JSON(s.svc.Health())
	})

	apiGroup.Post("/sandboxes", func(c *fiber.Ctx) error {
		var req sandbox.CreateRequest
		if len(c.Body()) > 0 {
			if err := c.BodyParser(&req); err != nil {
				return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
			}
		}
		if req.TenantID == "" {
			req.TenantID = strings.TrimSpace(c.Get("X-Tenant-ID"))
		}
		info, err := s.svc.Create(c.UserContext(), req)
		if err != nil {
			return respondError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(info)
	})

	apiGroup.Get("/sandboxes", func(c *fiber.Ctx) error {
		tenantID := strings.TrimSpace(c.Query("tenant_id"))
		if tenantID == "" {
			tenantID = strings.TrimSpace(c.Get("X-Tenant-ID"))
		}
		list := s.svc.List(tenantID)
		return c.JSON(fiber.Map{
			"sandboxes": list,
			"count":     len(list),
		})
	})

	apiGroup.Delete("/sandboxes", func(c *fiber.Ctx) error {
		destroyed := s.svc.DestroyAll()
		return c.JSON(fiber.Map{"destroyed": destroyed})
	})

	apiGroup.Get("/sandboxes/:id", func(c *fiber.Ctx) error {
		info, err := s.svc.Get(c.Params("id"))
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(info)
	})

	apiGroup.Delete("/sandboxes/:id", func(c *fiber.Ctx) error {
		if err := s.svc.Destroy(c.Params("id")); err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"deleted": c.Params("id")})
	})

	apiGroup.Post("/sandboxes/:id/internet", func(c *fiber.Ctx) error {
		var body struct {
			AllowInternet bool `json:"allow_internet"`
		}
		if err := c.BodyParser(&body); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
		}
		info, err := s.svc.SetInternet(c.Params("id"), body.AllowInternet)
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(info)
	})

	apiGroup.Post("/sandboxes/:id/exec", func(c *fiber.Ctx) error {
		var req sandbox.ExecRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
		}
		if len(req.Command) == 0 && strings.TrimSpace(req.Code) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "either 'code' or 'command' is required"})
		}
		res, err := s.svc.Exec(c.UserContext(), c.Params("id"), req)
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(res)
	})

	apiGroup.Get("/sandboxes/:id/files", func(c *fiber.Ctx) error {
		files, err := s.svc.ListFiles(c.UserContext(), c.Params("id"))
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"files": files})
	})

	apiGroup.Get("/sandboxes/:id/files/content", func(c *fiber.Ctx) error {
		relPath := strings.TrimSpace(c.Query("path"))
		if relPath == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "missing 'path' query parameter"})
		}
		fc, err := s.svc.ReadFile(c.UserContext(), c.Params("id"), relPath)
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(fc)
	})

	apiGroup.Get("/sandboxes/:id/files/download", func(c *fiber.Ctx) error {
		relPath := strings.TrimSpace(c.Query("path"))
		if relPath == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "missing 'path' query parameter"})
		}
		fc, err := s.svc.ReadFile(c.UserContext(), c.Params("id"), relPath)
		if err != nil {
			return respondError(c, err)
		}
		var data []byte
		if fc.IsBinary && fc.Base64 != "" {
			data, err = base64.StdEncoding.DecodeString(fc.Base64)
			if err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to decode binary file"})
			}
		} else {
			data = []byte(fc.Content)
		}

		ext := strings.ToLower(filepath.Ext(fc.Path))
		contentType := mime.TypeByExtension(ext)
		switch ext {
		case ".svg":
			contentType = "image/svg+xml"
		case ".json":
			contentType = "application/json"
		case ".py":
			contentType = "text/x-python; charset=utf-8"
		}
		if contentType == "" {
			contentType = "application/octet-stream"
		}

		baseName := filepath.Base(fc.Path)
		baseName = strings.ReplaceAll(baseName, `"`, "")
		c.Set(fiber.HeaderContentType, contentType)
		c.Set(fiber.HeaderContentDisposition, fmt.Sprintf(`attachment; filename="%s"`, baseName))
		return c.Send(data)
	})

	apiGroup.Post("/sandboxes/:id/services", func(c *fiber.Ctx) error {
		var req sandbox.StartServiceRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
		}
		if len(req.Command) == 0 && strings.TrimSpace(req.Code) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "either 'code' or 'command' is required"})
		}
		info, err := s.svc.StartService(c.UserContext(), c.Params("id"), req)
		if err != nil {
			return respondError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(info)
	})

	apiGroup.Get("/sandboxes/:id/services", func(c *fiber.Ctx) error {
		svcs, err := s.svc.ListServices(c.UserContext(), c.Params("id"))
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"services": svcs})
	})

	apiGroup.Delete("/sandboxes/:id/services/:name", func(c *fiber.Ctx) error {
		name := strings.TrimSpace(c.Params("name"))
		if name == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "service name is required"})
		}
		if err := s.svc.StopService(c.UserContext(), c.Params("id"), name); err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"stopped": name})
	})

	apiGroup.Post("/sandboxes/:id/files", func(c *fiber.Ctx) error {
		var req sandbox.WriteFileRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
		}
		if strings.TrimSpace(req.Path) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "'path' is required"})
		}
		if err := s.svc.WriteFile(c.UserContext(), c.Params("id"), req); err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"written": req.Path})
	})

	apiGroup.Delete("/sandboxes/:id/files", func(c *fiber.Ctx) error {
		relPath := strings.TrimSpace(c.Query("path"))
		if relPath == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "missing 'path' query parameter"})
		}
		if err := s.svc.DeleteFile(c.UserContext(), c.Params("id"), relPath); err != nil {
			return respondError(c, err)
		}
		return c.JSON(fiber.Map{"deleted": relPath})
	})

	apiGroup.Get("/sandboxes/:id/workspace/export", func(c *fiber.Ctx) error {
		id := c.Params("id")
		archive, err := s.svc.ExportWorkspace(c.UserContext(), id)
		if err != nil {
			return respondError(c, err)
		}
		safeID := strings.ReplaceAll(id, `"`, "")
		c.Set(fiber.HeaderContentType, "application/gzip")
		c.Set(fiber.HeaderContentDisposition, fmt.Sprintf(`attachment; filename="%s-workspace.tar.gz"`, safeID))
		return c.Send(archive)
	})

	apiGroup.Post("/sandboxes/:id/workspace/import", func(c *fiber.Ctx) error {
		body := c.Body()
		if len(body) == 0 {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "empty gzip archive body"})
		}
		res, err := s.svc.ImportWorkspace(c.UserContext(), c.Params("id"), bytes.NewReader(body))
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(res)
	})

	apiGroup.Post("/run", func(c *fiber.Ctx) error {
		var req sandbox.RunOnceRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid request body: " + err.Error()})
		}
		if len(req.Command) == 0 && strings.TrimSpace(req.Code) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "either 'code' or 'command' is required"})
		}
		if req.TenantID == "" {
			req.TenantID = strings.TrimSpace(c.Get("X-Tenant-ID"))
		}
		res, err := s.svc.RunOnce(c.UserContext(), req)
		if err != nil {
			return respondError(c, err)
		}
		return c.JSON(res)
	})

	// Real-time Go Fiber WebSocket stream of daemon/VM lifecycle events
	s.app.Use("/ws", func(c *fiber.Ctx) error {
		if websocket.IsWebSocketUpgrade(c) {
			return c.Next()
		}
		return fiber.ErrUpgradeRequired
	})

	s.app.Get("/ws/events", websocket.New(func(c *websocket.Conn) {
		evCh, unsub := s.svc.SubscribeEvents()
		defer unsub()

		h := s.svc.Health()
		_ = c.WriteJSON(sandbox.EngineEvent{
			Timestamp: time.Now().UTC(),
			Type:      "connected",
			Message:   "Connected to StrataVM live WebSocket stream",
			Meta: map[string]any{
				"active_sandboxes": h.ActiveSandboxes,
				"max_sandboxes":    h.MaxSandboxes,
			},
		})

		closedCh := make(chan struct{})
		go func() {
			defer close(closedCh)
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		}()

		pingTicker := time.NewTicker(25 * time.Second)
		defer pingTicker.Stop()

		for {
			select {
			case <-closedCh:
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				if err := c.WriteJSON(ev); err != nil {
					return
				}
			case <-pingTicker.C:
				if err := c.WriteMessage(websocket.PingMessage, nil); err != nil {
					return
				}
			}
		}
	}))

	// Live HTTP Preview Reverse Proxy into microVM web servers: /preview/:id/:port/*
	handlePreview := func(c *fiber.Ctx) error {
		id := c.Params("id")
		port, err := strconv.Atoi(c.Params("port"))
		if err != nil || port < 1024 || port > 65535 || port == 8080 {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"error": "preview port must be between 1024 and 65535 (excluding guest-agent port 8080)",
			})
		}

		ip, err := s.svc.SandboxIP(id)
		if err != nil {
			return respondError(c, err)
		}

		subPath := strings.TrimPrefix(c.Params("*"), "/")
		querySuffix := ""
		if qs := string(c.Request().URI().QueryString()); qs != "" {
			querySuffix = "?" + qs
		}

		directURL := fmt.Sprintf("http://%s:%d/%s%s", ip, port, subPath, querySuffix)
		if err := proxy.Do(c, directURL); err != nil {
			// Fallback through in-guest loopback proxy (:8080/proxy/:port/*) so servers
			// bound to 127.0.0.1 / localhost / ::1 still render cleanly in previews.
			fallbackURL := fmt.Sprintf("http://%s:8080/proxy/%d/%s%s", ip, port, subPath, querySuffix)
			if fbErr := proxy.Do(c, fallbackURL); fbErr != nil {
				return c.Status(fiber.StatusBadGateway).JSON(fiber.Map{
					"error": fmt.Sprintf("could not reach web server inside %s on port %d: %v (loopback fallback: %v)", id, port, err, fbErr),
				})
			}
		}
		// Allow embedding previewed sandbox web apps in the Studio iframe
		c.Response().Header.Del("X-Frame-Options")
		return nil
	}

	s.app.All("/preview/:id/:port", func(c *fiber.Ctx) error {
		if !strings.HasSuffix(c.Path(), "/") {
			target := fmt.Sprintf("/preview/%s/%s/", c.Params("id"), c.Params("port"))
			if qs := string(c.Request().URI().QueryString()); qs != "" {
				target += "?" + qs
			}
			return c.Redirect(target, fiber.StatusTemporaryRedirect)
		}
		return handlePreview(c)
	})
	s.app.All("/preview/:id/:port/*", handlePreview)
}
