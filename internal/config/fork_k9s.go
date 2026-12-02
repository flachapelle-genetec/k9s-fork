package config

const (
	DefaultAfterContextView   = "ns"
	DefaultAfterNamespaceView = "workloads"
)

func (k *K9s) GetAfterContextView() string {
	k.mx.RLock()
	defer k.mx.RUnlock()

	if k.AfterContextView == "" {
		return DefaultAfterContextView
	}

	return k.AfterContextView
}

func (k *K9s) GetAfterNamespaceView() string {
	k.mx.RLock()
	defer k.mx.RUnlock()

	if k.AfterNamespaceView == "" {
		return DefaultAfterNamespaceView
	}

	return k.AfterNamespaceView
}

func (k *K9s) IsRememberLastNamespace() bool {
	k.mx.RLock()
	defer k.mx.RUnlock()

	return k.RememberLastNamespace == nil || *k.RememberLastNamespace
}

func (k *K9s) forkKeepSavedNamespace() bool {
	if !k.IsRememberLastNamespace() {
		return false
	}
	cfg := k.getActiveConfig()
	if cfg == nil || cfg.Context == nil || cfg.Context.Namespace == nil {
		return false
	}

	return cfg.Context.Namespace.Active != ""
}
