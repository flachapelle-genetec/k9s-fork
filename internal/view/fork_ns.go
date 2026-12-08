package view

import (
	"context"

	"github.com/derailed/k9s/internal/client"
)

func (n *Namespace) Init(ctx context.Context) error {
	if err := n.ResourceViewer.Init(ctx); err != nil {
		return err
	}
	ns := n.App().Config.ActiveNamespace()
	id := client.FQN(client.ClusterScope, ns)
	if client.IsAllNamespaces(ns) {
		id = client.NamespaceAll
	}
	n.GetTable().SetInitialSelection(id)

	return nil
}
