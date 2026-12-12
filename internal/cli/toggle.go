package cli

import (
	"context"
	"fmt"

	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/hook"
)

type togglePayload struct {
	Scope   string               `json:"scope"`
	Enabled bool                 `json:"enabled"`
	Hooks   []hook.InstallResult `json:"hooks,omitempty"`
}

type statusPayload struct {
	config.EnabledState
	HooksInstalled  *bool  `json:"hooks_installed,omitempty"`
	HooksDir        string `json:"hooks_dir,omitempty"`
	CustomHooksPath *bool  `json:"custom_hooks_path,omitempty"`
}

func (a *App) enable(ctx context.Context, args []string) error {
	return a.setEnabled(ctx, "enable", true, args)
}

func (a *App) disable(ctx context.Context, args []string) error {
	return a.setEnabled(ctx, "disable", false, args)
}

func (a *App) setEnabled(ctx context.Context, name string, value bool, args []string) error {
	f := options(name)
	global := f.Bool("global", false, "apply to global Git configuration")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	r := a.repo()
	store := config.NewStore(r)
	if *global {
		if err := store.SetGlobalEnabled(ctx, value); err != nil {
			return err
		}
		if *f.json {
			return a.output(togglePayload{Scope: "global", Enabled: value})
		}
		if value {
			fmt.Fprintln(a.stdout, "Enabled lamel by default for all Git repositories (global)")
		} else {
			fmt.Fprintln(a.stdout, "Disabled lamel by default for all Git repositories (global)")
		}
		return nil
	}
	if _, err := r.TopLevel(ctx); err != nil {
		return err
	}
	var hooks []hook.InstallResult
	if value {
		var err error
		hooks, err = a.services(r).hooks.Install(ctx, a.executable)
		if err != nil {
			return err
		}
	}
	if err := store.SetEnabled(ctx, value); err != nil {
		return err
	}
	if *f.json {
		return a.output(togglePayload{Scope: "local", Enabled: value, Hooks: hooks})
	}
	if value {
		fmt.Fprintln(a.stdout, "Enabled lamel for current repository (local)")
		for _, h := range hooks {
			fmt.Fprintln(a.stdout, h.Hook, h.Action, h.Path)
		}
	} else {
		fmt.Fprintln(a.stdout, "Disabled lamel for current repository (local)")
	}
	return nil
}

func formatOptBool(v *bool) string {
	if v == nil {
		return "unset"
	}
	if *v {
		return "enabled"
	}
	return "disabled"
}

func (a *App) status(ctx context.Context, args []string) error {
	f := options("status")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	r := a.repo()
	_, repoErr := r.TopLevel(ctx)
	inRepo := repoErr == nil
	state, err := config.NewStore(r).ResolveEnabledState(ctx, inRepo)
	if err != nil {
		return err
	}
	payload := statusPayload{EnabledState: state}
	if inRepo {
		installed, hooksDir, custom, err := a.services(r).hooks.Status(ctx)
		if err != nil {
			return err
		}
		payload.HooksInstalled = &installed
		payload.HooksDir = hooksDir
		payload.CustomHooksPath = &custom
	}
	if *f.json {
		return a.output(payload)
	}
	effective := "disabled"
	if state.Enabled {
		effective = "enabled"
	}
	if !inRepo {
		fmt.Fprintf(a.stdout, "Effective: %s (source: %s)\nGlobal default: %s\n", effective, state.Source, formatOptBool(state.Global))
		return nil
	}
	hooksState := "not installed"
	if payload.HooksInstalled != nil && *payload.HooksInstalled {
		hooksState = "installed"
	}
	fmt.Fprintf(a.stdout, "Effective: %s (source: %s)\nLocal: %s\nGlobal default: %s\nGit hooks: %s (%s)\n", effective, state.Source, formatOptBool(state.Local), formatOptBool(state.Global), hooksState, payload.HooksDir)
	return nil
}
