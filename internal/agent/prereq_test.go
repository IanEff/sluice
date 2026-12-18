package agent_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestRouterCheckPrerequisites(t *testing.T) {
	t.Run("CheckPrerequisites when a live agent runs unconfined reports its path and first version line", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `if [ "$1" = "--version" ]; then printf 'codex-cli 9.9.9\nsecond line\n'; fi`)
		got, err := agent.NewRouter(newHost(t, nil)).CheckPrerequisites(t.Context(), orchestrator.RoleWriter,
			orchestrator.AgentPin{Vendor: "codex", Model: "m-1", Binary: stub}, false)
		if err != nil {
			t.Fatalf("CheckPrerequisites() unexpected err: %v", err)
		}
		if got.Binary != stub || got.Version != "codex-cli 9.9.9" {
			t.Errorf("report = %+v, want the stub path and its first version line", got)
		}
	})

	t.Run("CheckPrerequisites when the fake script exists needs nothing else", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `true`)
		got, err := agent.NewRouter(newHost(t, nil)).CheckPrerequisites(t.Context(), orchestrator.RoleReviewer,
			orchestrator.AgentPin{Vendor: "fake", Model: "m-1", Binary: stub}, true)
		if err != nil || got.Binary != stub || got.Version != "" {
			t.Errorf("report = %+v (err %v), want the script and no version", got, err)
		}
	})

	t.Run("CheckPrerequisites when the executable is missing says so", func(t *testing.T) {
		setupHost(t)
		_, err := agent.NewRouter(newHost(t, nil)).CheckPrerequisites(t.Context(), orchestrator.RoleWriter,
			orchestrator.AgentPin{Vendor: "codex", Model: "m-1", Binary: filepath.Join(t.TempDir(), "nope")}, false)
		if !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("err = %v, want ErrInvalidConfig naming the missing executable", err)
		}
	})

	t.Run("CheckPrerequisites when a required sandbox is unavailable refuses", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `true`)
		_, err := agent.NewRouter(newHost(t, nil)).CheckPrerequisites(t.Context(), orchestrator.RoleWriter,
			orchestrator.AgentPin{Vendor: "codex", Model: "m-1", Binary: stub}, true)
		if !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("err = %v, want ErrInvalidConfig for the missing sandbox", err)
		}
	})

	t.Run("CheckPrerequisites when the vendor is unknown refuses", func(t *testing.T) {
		_, err := agent.NewRouter(newHost(t, nil)).CheckPrerequisites(t.Context(), orchestrator.RoleWriter,
			orchestrator.AgentPin{Vendor: "nobody", Model: "m-1"}, false)
		if !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("err = %v, want ErrInvalidConfig", err)
		}
	})

	t.Run("CheckPrerequisites when the agent would run confined checks the login the same way a turn does", func(t *testing.T) {
		auth := setupHost(t)
		stub := writeScript(t, `echo v1`)
		pin := orchestrator.AgentPin{Vendor: "codex", Model: "m-1", Binary: stub}
		router := agent.NewRouter(newRecordingExecutor(t))

		if _, err := router.CheckPrerequisites(t.Context(), orchestrator.RoleWriter, pin, true); err != nil {
			t.Fatalf("with a codex login: unexpected err: %v", err)
		}
		if err := os.Remove(auth); err != nil {
			t.Fatal(err)
		}
		if _, err := router.CheckPrerequisites(t.Context(), orchestrator.RoleWriter, pin, true); !errors.Is(err, agent.ErrNoLogin) {
			t.Errorf("without a login: err = %v, want ErrNoLogin", err)
		}
		// A turn would refuse for the same reason.
		spec := confinedSpec(t, orchestrator.RoleWriter, "codex", stub)
		if _, err := router.Invoke(t.Context(), spec); !errors.Is(err, agent.ErrNoLogin) {
			t.Errorf("Invoke() err = %v, want the same ErrNoLogin", err)
		}
	})

	t.Run("CheckPrerequisites when a claude agent has no token or key asks for one", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `echo v1`)
		_, err := agent.NewRouter(newRecordingExecutor(t)).CheckPrerequisites(t.Context(), orchestrator.RoleReviewer,
			orchestrator.AgentPin{Vendor: "claude", Model: "m-1", Binary: stub}, true)
		if !errors.Is(err, agent.ErrNoLogin) {
			t.Errorf("err = %v, want ErrNoLogin", err)
		}
	})
}
