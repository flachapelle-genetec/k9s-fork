package view

import (
	"log/slog"

	"github.com/derailed/k9s/internal/client"
	"github.com/derailed/k9s/internal/slogs"
	"github.com/derailed/k9s/internal/view/cmd"
)

func (a *App) forkViewAfterContext(force bool) string {
	if force {
		return a.Config.K9s.GetAfterContextView()
	}

	return a.Config.ActiveView()
}

func (a *App) forkGotoAfterContext(force bool) error {
	p := cmd.NewInterpreter(a.forkViewAfterContext(force))
	clearStack := true
	if force && !p.IsContextCmd() {
		if err := a.inject(NewContext(client.CtGVR), true); err != nil {
			return err
		}
		clearStack = false
	}
	if err := a.command.run(p, "", clearStack, true); err != nil {
		return err
	}
	if !clearStack {
		a.Config.SetActiveView(p.GetLine())
	}

	return nil
}

func (a *App) forkViewAfterNamespace() string {
	return a.Config.K9s.GetAfterNamespaceView()
}

func (a *App) forkPersistNamespace() {
	if !a.Config.K9s.IsRememberLastNamespace() {
		return
	}
	if err := a.Config.Save(true); err != nil {
		slog.Error("Fail to save last namespace", slogs.Subsys, "config", slogs.Error, err)
	}
}
