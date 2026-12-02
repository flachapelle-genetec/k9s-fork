package view

import (
	"log/slog"

	"github.com/derailed/k9s/internal/slogs"
)

func (a *App) forkViewAfterContext(force bool) string {
	if force {
		return a.Config.K9s.GetAfterContextView()
	}

	return a.Config.ActiveView()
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
