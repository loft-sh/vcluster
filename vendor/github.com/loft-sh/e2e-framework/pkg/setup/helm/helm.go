package helm

import (
	"context"
	"fmt"

	"github.com/loft-sh/e2e-framework/pkg/setup"
	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	"sigs.k8s.io/e2e-framework/pkg/envfuncs"
	"sigs.k8s.io/e2e-framework/third_party/helm"
)

type managerKey string

func managerFrom(ctx context.Context, clusterName string) *helm.Manager {
	if m := ctx.Value(managerKey(clusterName)); m != nil {
		return m.(*helm.Manager)
	}

	return nil
}

func withManager(ctx context.Context, clusterName string, m *helm.Manager) context.Context {
	return context.WithValue(ctx, managerKey(clusterName), m)
}

func createManager(clusterName string) setup.Func {
	return func(ctx context.Context) (context.Context, error) {
		c, ok := envfuncs.GetClusterFromContext(ctx, clusterName)
		if !ok {
			return ctx, fmt.Errorf("cluster not found")
		}

		return withManager(ctx, clusterName, helm.New(c.GetKubeconfig())), nil
	}
}

func getOrCreateManager(ctx context.Context, clusterName string) (context.Context, *helm.Manager, error) {
	if clusterName == "" {
		clusterName = cluster.CurrentClusterNameFrom(ctx)
	}

	manager := managerFrom(ctx, clusterName)
	if manager != nil {
		return ctx, manager, nil
	}

	c := cluster.From(ctx, clusterName)
	if c == nil {
		return nil, nil, fmt.Errorf("get or create manager: context cluster is nil")
	}

	manager = helm.New(c.GetKubeconfig())
	return withManager(ctx, clusterName, manager), manager, nil
}

type opts struct {
	options     []helm.Option
	clusterName string
}

func processOpts(o ...Option) *opts {
	options := &opts{}
	for _, opt := range o {
		opt(options)
	}
	return options
}

type Option func(*opts)

func WithClusterName(name string) Option {
	return func(opts *opts) {
		opts.clusterName = name
	}
}

func WithHelmOptions(options ...helm.Option) Option {
	return func(o *opts) {
		o.options = options
	}
}

// Install installs a Helm chart.
func Install(o ...Option) setup.Func {
	return func(ctx context.Context) (context.Context, error) {
		options := processOpts(o...)

		var (
			err     error
			manager *helm.Manager
		)
		ctx, manager, err = getOrCreateManager(ctx, options.clusterName)
		if err != nil {
			return nil, err
		}

		if err := manager.RunInstall(options.options...); err != nil {
			return ctx, fmt.Errorf("cannot install Helm chart: %w", err)
		}

		return ctx, nil
	}
}

// Upgrade upgrades a Helm chart.
func Upgrade(o ...Option) setup.Func {
	return func(ctx context.Context) (context.Context, error) {
		options := processOpts(o...)

		var (
			err     error
			manager *helm.Manager
		)
		ctx, manager, err = getOrCreateManager(ctx, options.clusterName)
		if err != nil {
			return nil, err
		}

		if err := manager.RunUpgrade(options.options...); err != nil {
			return ctx, fmt.Errorf("cannot upgrade Helm chart: %w", err)
		}

		return ctx, nil
	}
}

// Uninstall uninstalls a Helm chart.
func Uninstall(o ...Option) setup.Func {
	return func(ctx context.Context) (context.Context, error) {
		options := processOpts(o...)

		var (
			err     error
			manager *helm.Manager
		)
		ctx, manager, err = getOrCreateManager(ctx, options.clusterName)
		if err != nil {
			return nil, err
		}

		if err := manager.RunUninstall(options.options...); err != nil {
			return ctx, fmt.Errorf("cannot uninstall Helm chart: %w", err)
		}

		return ctx, nil
	}
}
