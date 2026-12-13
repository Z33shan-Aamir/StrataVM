package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/spf13/cobra"
)

// runCodeHarness is the cobra entry point for `strata code`. It resolves the
// configuration, then hands off to the TUI (interactive terminal) or the plain
// line renderer (pipes, CI, --no-tui).
func runCodeHarness(_ *cobra.Command, args []string) error {
	prompt := strings.TrimSpace(strings.Join(args, " "))

	apiKey := strings.TrimSpace(codeAPIKey)
	if apiKey == "" {
		apiKey = loadEnvFallback("GEMINI_API_KEY")
	}
	if apiKey == "" {
		return errors.New("OpenRouter API key not found: set GEMINI_API_KEY in .env / web/.env or pass --api-key")
	}

	projectDir := strings.TrimSpace(codeDir)
	if projectDir == "" {
		projectDir, _ = os.Getwd()
	}

	cfg := harnessConfig{
		Prompt:     prompt,
		Dir:        strings.TrimSpace(codeDir),
		OutDir:     strings.TrimSpace(codeOutDir),
		SandboxID:  strings.TrimSpace(codeSandbox),
		Model:      resolveHarnessModel(codeModel),
		APIKey:     apiKey,
		MaxTurns:   codeMaxTurns,
		KeepVM:     codeKeepVM,
		NoNet:      codeNoNet,
		AutoYes:    codeAutoYes,
		ProjectDir: projectDir,
	}

	if codeNoTUI || !stdoutIsTTY() {
		return runPlainHarness(cfg)
	}
	return runTUIHarness(cfg)
}

// stdoutIsTTY reports whether stdout is an interactive terminal.
func stdoutIsTTY() bool { return isTerminal(os.Stdout) }

// stdinIsTTY reports whether stdin is an interactive terminal. Piped stdin
// means "read the task list, then exit" instead of waiting for more input.
func stdinIsTTY() bool { return isTerminal(os.Stdin) }

// ---------------------------------------------------------------------------
// Shared runner: owns the microVM session and turns prompts into events.
// ---------------------------------------------------------------------------

// harnessRunner drives a harnessSession from a stream of prompts and publishes
// progress on `events`. The TUI and the plain renderer both consume it, so the
// agent behaviour is identical in both modes.
type harnessRunner struct {
	sess      *harnessSession
	events    chan harnessEvent
	prompts   chan string
	decisions chan bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	autoExport bool
}

func newHarnessRunner(cfg harnessConfig) *harnessRunner {
	ctx, cancel := context.WithCancel(context.Background())
	r := &harnessRunner{
		events:     make(chan harnessEvent, 1024),
		prompts:    make(chan string, 8),
		decisions:  make(chan bool, 4),
		ctx:        ctx,
		cancel:     cancel,
		autoExport: !codeNoAutoExp,
	}
	r.sess = newHarnessSession(cfg, func(ev harnessEvent) {
		select {
		case r.events <- ev:
		case <-r.ctx.Done():
		}
	})
	return r
}

// Start launches the session goroutine and closes `events` when it ends.
func (r *harnessRunner) Start() {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer close(r.events)
		defer r.sess.Close()
		r.loop()
	}()
}

func (r *harnessRunner) loop() {
	s := r.sess
	s.StartLog()

	if err := s.Provision(r.ctx); err != nil {
		r.fail(err)
		return
	}
	if err := s.ImportProject(r.ctx); err != nil {
		r.fail(err)
		return
	}

	for {
		var prompt string
		select {
		case <-r.ctx.Done():
			return
		case p, ok := <-r.prompts:
			if !ok {
				return
			}
			prompt = strings.TrimSpace(p)
		}
		if prompt == "" {
			continue
		}

		if _, err := s.RunPrompt(r.ctx, prompt); err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			r.fail(err)
			return
		}

		diff, err := s.PrepareDiff(r.ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			r.fail(err)
			return
		}
		if len(diff.Added)+len(diff.Modified)+len(diff.Deleted) == 0 {
			s.send(harnessEvent{Kind: evInfo, Text: "No files changed in /workspace."})
			s.phase("idle", "Ready for the next task")
			continue
		}

		approved := shouldAutoExport(s.Verified(), r.autoExport, s.cfg.AutoYes)
		if approved && !s.Verified() {
			s.send(harnessEvent{Kind: evInfo, Text: "Exporting despite a failing command (--yes)."})
		}
		if !approved {
			s.send(harnessEvent{
				Kind: evApprove,
				Text: fmt.Sprintf("Run did not verify clean (%d failing command(s)). Export %d changed file(s)?",
					s.Failures(), len(diff.Added)+len(diff.Modified)),
			})
			select {
			case <-r.ctx.Done():
				return
			case ok := <-r.decisions:
				approved = ok
			}
		}
		if !approved {
			s.send(harnessEvent{Kind: evInfo, Text: "Export declined — host filesystem untouched."})
			s.phase("idle", "Ready for the next task")
			continue
		}

		if _, _, err := s.ExportDiff(diff); err != nil {
			r.fail(err)
			return
		}
		s.phase("idle", "Ready for the next task")
	}
}

func (r *harnessRunner) fail(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	r.sess.send(harnessEvent{Kind: evError, Err: err, Text: err.Error()})
}

// Submit queues a prompt for the agent.
func (r *harnessRunner) Submit(prompt string) {
	select {
	case r.prompts <- prompt:
	case <-r.ctx.Done():
	}
}

// Decide answers a pending export question.
func (r *harnessRunner) Decide(ok bool) {
	select {
	case r.decisions <- ok:
	case <-r.ctx.Done():
	}
}

// Stop cancels the session and waits for the microVM to be torn down.
func (r *harnessRunner) Stop() {
	r.cancel()
	r.wg.Wait()
}

// shouldAutoExport decides whether the host may be written without asking.
//
//	verified && autoExport  -> yes, the run cleaned up after itself
//	!verified && yes        -> yes, but only because --yes was passed explicitly
//	otherwise               -> no, hold the diff and ask a human
func shouldAutoExport(verified, autoExport, yes bool) bool {
	if verified && autoExport {
		return true
	}
	return yes
}

// ---------------------------------------------------------------------------
// Plain (non-TTY) renderer
// ---------------------------------------------------------------------------

func printHarnessEvent(ev harnessEvent) {
	switch ev.Kind {
	case evPhase:
		fmt.Printf("[%s] %s\n", ev.Phase, ev.Text)
	case evInfo:
		fmt.Printf("[StrataVM] %s\n", ev.Text)
	case evUser:
		fmt.Printf("\n> %s\n", ev.Text)
	case evAssistant:
		fmt.Printf("\n%s\n", ev.Text)
	case evToolStart:
		fmt.Printf("  -> %s(%s)\n", ev.Tool, ev.Input)
	case evToolResult:
		if ev.IsExec {
			fmt.Printf("  <- %s: exit %d (%d ms) %s\n", ev.Tool, ev.ExitCode, ev.DurationMs, ev.Text)
		} else {
			fmt.Printf("  <- %s: %s\n", ev.Tool, ev.Text)
		}
	case evDiff:
		printDiff(ev.Diff)
	case evExport:
		fmt.Printf("[StrataVM] Exported %d file(s) to %s\n", ev.Files, ev.OutDir)
	case evError:
		fmt.Printf("[StrataVM] ERROR: %s\n", ev.Text)
	}
}

func printDiff(diff *workspaceDiff) {
	if diff == nil {
		return
	}
	fmt.Println("\n=== Workspace changes ===")
	if len(diff.Added)+len(diff.Modified)+len(diff.Deleted) == 0 {
		fmt.Println("No files were created or modified in /workspace.")
		return
	}
	for _, f := range diff.Added {
		fmt.Printf("  + [ADDED]    %s (%d B)\n", f.Path, len(f.Data))
	}
	for _, f := range diff.Modified {
		fmt.Printf("  ~ [MODIFIED] %s (%d B)\n", f.Path, len(f.Data))
	}
	for _, p := range diff.Deleted {
		fmt.Printf("  - [DELETED in VM] %s (host copy preserved)\n", p)
	}
}

// runPlainHarness is the streaming, non-interactive renderer. It still supports
// multi-turn conversation when stdin is a pipe with several lines.
func runPlainHarness(cfg harnessConfig) error {
	sess := newHarnessSession(cfg, printHarnessEvent)
	sess.StartLog()
	defer sess.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := sess.Provision(ctx); err != nil {
		return err
	}
	if err := sess.ImportProject(ctx); err != nil {
		return err
	}

	stdin := bufio.NewReader(os.Stdin)
	interactive := stdinIsTTY()
	nextPrompt := cfg.Prompt
	// A non-interactive run with the task on the command line does the work
	// once and exits, so `./strata code --no-tui "..." < /dev/null` terminates
	// instead of waiting forever for a second prompt.
	oneShot := !interactive && nextPrompt != ""

	for {
		prompt := nextPrompt
		nextPrompt = ""
		if prompt == "" {
			if !interactive {
				return nil
			}
			fmt.Print("\n> ")
			line, err := stdin.ReadString('\n')
			if err != nil && strings.TrimSpace(line) == "" {
				return nil
			}
			prompt = strings.TrimSpace(line)
			if prompt == "" || prompt == "exit" || prompt == "quit" {
				return nil
			}
		}

		if _, err := sess.RunPrompt(ctx, prompt); err != nil {
			return err
		}

		diff, err := sess.PrepareDiff(ctx)
		if err != nil {
			return err
		}
		if len(diff.Added)+len(diff.Modified)+len(diff.Deleted) == 0 {
			fmt.Println("[StrataVM] No files changed in /workspace.")
			if oneShot {
				return nil
			}
			continue
		}

		approved := shouldAutoExport(sess.Verified(), !codeNoAutoExp, codeAutoYes)
		if approved && !sess.Verified() {
			fmt.Println("[StrataVM] Exporting despite a failing command (--yes).")
		}
		if !approved && interactive {
			fmt.Printf("\nExport %d file(s) to %q? [y/N]: ", len(diff.Added)+len(diff.Modified), sess.ResolveOutDir())
			ans, _ := stdin.ReadString('\n')
			ans = strings.ToLower(strings.TrimSpace(ans))
			approved = ans == "y" || ans == "yes"
		}
		if !approved {
			fmt.Println("[StrataVM] Export held: the run did not verify clean. Host filesystem left untouched.")
			if oneShot {
				return nil
			}
			continue
		}
		outDir, n, err := sess.ExportDiff(diff)
		if err != nil {
			return err
		}
		if n > 0 {
			fmt.Printf("[StrataVM] Exported %d file(s) safely to %s\n", n, outDir)
		}
		if oneShot {
			return nil
		}
	}
}
