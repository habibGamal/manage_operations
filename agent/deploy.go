package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// deployRun carries the state of one deploy command.
type deployRun struct {
	a          *Agent
	em         *Emitter
	failures   []string
	backupNote string // failed backup step, reported in finished.message
	exit       int
	mu         sync.Mutex // serialises output handling (stdout/stderr callbacks)
}

func (d *deployRun) logLine(stream, line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.em.Log(stream, line)
}

func (d *deployRun) note(format string, args ...any) {
	d.logLine("agent", fmt.Sprintf(format, args...))
}

func (d *deployRun) fail(step string, code int, reason string) {
	d.failures = append(d.failures, fmt.Sprintf("%s: %s", step, reason))
	if d.exit == 0 && code != 0 {
		d.exit = code
	}
}

// exec runs spec streaming its output as log events; err describes failure.
func (d *deployRun) exec(ctx context.Context, spec CmdSpec, handler func(stream, line string)) (int, error) {
	if handler == nil {
		handler = d.logLine
	}
	code, err := d.a.Runner.Run(ctx, spec, handler)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return code, errors.New("timed out")
	case errors.Is(err, context.Canceled):
		return code, errors.New("cancelled (agent shutting down)")
	case err != nil:
		return code, err
	case code != 0:
		return code, fmt.Errorf("exit status %d", code)
	}
	return 0, nil
}

// step runs fn between started and done/failed step events.
func (d *deployRun) step(key, label string, fn func() (int, error)) bool {
	d.em.Step(key, label, "started")
	code, err := fn()
	if err != nil {
		d.em.Step(key, label, "failed")
		d.fail(key, code, err.Error())
		return false
	}
	d.em.Step(key, label, "done")
	return true
}

func (a *Agent) artisan(args ...string) CmdSpec {
	return CmdSpec{Dir: a.P.LaravelDir(), AsUser: a.RunAsUser, Name: "php", Args: append([]string{"artisan"}, args...)}
}

// runDeploy implements contract section 5.
func (a *Agent) runDeploy(parent context.Context, em *Emitter) Finish {
	d := &deployRun{a: a, em: em}
	ctx, cancel := context.WithTimeout(parent, a.DeployTimeout)
	defer cancel()
	// Cleanup always runs, even after timeout or shutdown.
	cleanCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(parent), 3*time.Minute)
	}

	before := a.gitDescribe(ctx)
	d.backupNote = d.backupStep(ctx)

	// 2. maintenance on. A failure is recorded but the deploy goes on: a broken
	// app is exactly when an update is needed.
	d.step("maintenance_on", "Enabling maintenance mode", func() (int, error) {
		return d.exec(ctx, a.artisan("down"), nil)
	})

	// 3. pull
	pullOK := d.step("pull", "Pulling latest code", func() (int, error) {
		if c, err := d.exec(ctx, a.gitSpec("reset", "--hard"), nil); err != nil {
			return c, err
		}
		return d.exec(ctx, a.gitSpec("pull"), nil)
	})

	// 4. deploy.sh
	if pullOK {
		d.runDeploySh(ctx)
	} else {
		em.Step("deploy_sh", "Running deploy.sh", "skipped")
	}

	// 5. MariaDB backup settings (protocol 7.2), before the site comes back.
	{
		c, cancel := cleanCtx()
		d.dbConfigStep(c)
		cancel()
	}

	// 6. maintenance off, always.
	{
		c, cancel := cleanCtx()
		d.step("maintenance_off", "Disabling maintenance mode", func() (int, error) {
			return d.exec(c, a.artisan("up"), nil)
		})
		cancel()
	}

	// 7. health
	var after string
	{
		c, cancel := cleanCtx()
		d.step("health", "Checking the application", func() (int, error) { return d.health(c) })
		after = a.gitDescribe(c)
		cancel()
	}
	a.mu.Lock()
	a.posVer, a.posVerT = after, time.Now()
	a.mu.Unlock()

	f := Finish{Deploy: true, ExitCode: d.exit, Before: strPtr(before), After: strPtr(after)}
	if len(d.failures) == 0 {
		f.Status = "succeeded"
	} else {
		f.Status = "failed"
		f.Message = strings.Join(d.failures, "; ")
		if f.ExitCode == 0 {
			f.ExitCode = 1
		}
	}
	if d.backupNote != "" {
		if f.Message != "" {
			f.Message += "; "
		}
		f.Message += "backup step failed: " + d.backupNote
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.Message = fmt.Sprintf("deploy exceeded %s timeout; %s", a.DeployTimeout, f.Message)
	}
	return f
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// runDeploySh copies deploy.sh to a temp file and runs it with /bin/sh. The
// "deploy_sh" step stays open for the whole run; `::step::` markers inside it
// create sub-steps (the previous sub-step becomes done).
func (d *deployRun) runDeploySh(ctx context.Context) {
	a := d.a
	const key, label = "deploy_sh", "Running deploy.sh"
	d.em.Step(key, label, "started")
	src := a.P.LaravelDir() + "/deploy.sh"
	data, err := os.ReadFile(src)
	if err != nil {
		d.em.Step(key, label, "failed")
		d.fail(key, 1, "cannot read deploy.sh: "+err.Error())
		return
	}
	tmp, err := os.CreateTemp("", "turbo-deploy-*.sh")
	if err != nil {
		d.em.Step(key, label, "failed")
		d.fail(key, 1, "cannot create temp copy: "+err.Error())
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		d.em.Step(key, label, "failed")
		d.fail(key, 1, "cannot write temp copy")
		return
	}
	_ = os.Chmod(tmp.Name(), 0o700)

	var subKey, subLabel string
	handler := func(stream, line string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if k, l, ok := parseMarker(line); ok {
			if subKey != "" {
				d.em.Step(subKey, subLabel, "done")
			}
			subKey, subLabel = k, l
			d.em.Step(k, l, "started")
			return
		}
		d.em.Log(stream, line)
	}
	code, err := d.exec(ctx, CmdSpec{
		Dir: a.P.LaravelDir(), Env: []string{"TURBO_AGENT=1"},
		Name: "/bin/sh", Args: []string{tmp.Name()},
	}, handler)
	d.mu.Lock()
	defer d.mu.Unlock()
	status := "done"
	if err != nil {
		status = "failed"
	}
	if subKey != "" {
		d.em.Step(subKey, subLabel, status)
	}
	d.em.Step(key, label, status)
	if err != nil {
		d.fail(key, code, err.Error())
	}
}

// health: `php artisan --version` must exit 0 and the site must not answer 5xx
// (or fail to connect at all).
func (d *deployRun) health(ctx context.Context) (int, error) {
	a := d.a
	if c, err := d.exec(ctx, a.artisan("--version"), nil); err != nil {
		return c, fmt.Errorf("php artisan --version: %w", err)
	}
	attempts := a.HealthAttempts
	if attempts < 1 {
		attempts = 1
	}
	var last string
	for i := 0; i < attempts; i++ {
		if i > 0 && !sleepCtx(ctx, a.HealthDelay) {
			break
		}
		out, code, err := a.capture(ctx, CmdSpec{Name: "curl", Args: []string{
			"-s", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", "15", "http://127.0.0.1/"}})
		last = out
		n, convErr := strconv.Atoi(out)
		if err == nil && code == 0 && convErr == nil && n > 0 && n < 500 {
			d.note("health check: HTTP %d", n)
			return 0, nil
		}
		d.note("health check attempt %d/%d: HTTP %q (curl exit %d)", i+1, attempts, out, code)
	}
	return 1, fmt.Errorf("http health check failed (last status %q)", last)
}
