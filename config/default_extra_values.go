package config

import (
	"fmt"
	"strings"
)

type StoreType string

const (
	StoreTypeEmbeddedEtcd     StoreType = "embedded-etcd"
	StoreTypeExternalEtcd     StoreType = "external-etcd"
	StoreTypeDeployedEtcd     StoreType = "deployed-etcd"
	StoreTypeEmbeddedDatabase StoreType = "embedded-database"
	StoreTypeExternalDatabase StoreType = "external-database"
)

// Shared reports whether all control plane replicas see the same data.
// Embedded SQLite lives on each pod's own volume, so only one pod may serve.
func (s StoreType) Shared() bool {
	switch s {
	case StoreTypeEmbeddedEtcd, StoreTypeExternalEtcd, StoreTypeDeployedEtcd, StoreTypeExternalDatabase:
		return true
	case StoreTypeEmbeddedDatabase:
		return false
	}
	return false
}

// K8SVersionMap holds the supported k8s api servers
var K8SVersionMap = map[string]string{
	"1.37": "ghcr.io/loft-sh/kubernetes:v1.37.4",
	"1.36": "ghcr.io/loft-sh/kubernetes:v1.36.6",
	"1.35": "ghcr.io/loft-sh/kubernetes:v1.35.10",
}

// K8SEtcdVersionMap holds the supported etcd
var K8SEtcdVersionMap = map[string]string{
	"1.37": "registry.k8s.io/etcd:3.7.4-0",
	"1.36": "registry.k8s.io/etcd:3.6.16-0",
	"1.35": "registry.k8s.io/etcd:3.6.16-0",
}

// ExtraValuesOptions holds the chart options
type ExtraValuesOptions struct {
	Expose   bool
	NodePort bool

	DisableTelemetry    bool
	InstanceCreatorType string
	MachineID           string
	PlatformInstanceID  string
	PlatformUserID      string
}

type KubernetesVersion struct {
	Major string
	Minor string
}

func GetExtraValuesNoDiff(options *ExtraValuesOptions) (*Config, error) {
	toConfig, err := getExtraValues(options)
	if err != nil {
		return nil, fmt.Errorf("get extra values: %w", err)
	}

	return toConfig, nil
}

func GetExtraValues(options *ExtraValuesOptions) (string, error) {
	fromConfig, err := NewDefaultConfig()
	if err != nil {
		return "", err
	}

	toConfig, err := GetExtraValuesNoDiff(options)
	if err != nil {
		return "", fmt.Errorf("get extra values: %w", err)
	}

	return Diff(fromConfig, toConfig)
}

func getExtraValues(options *ExtraValuesOptions) (*Config, error) {
	vConfig, err := NewDefaultConfig()
	if err != nil {
		return nil, err
	}

	// add common release values
	addCommonReleaseValues(vConfig, options)
	return vConfig, nil
}

func ParseImageRef(ref string, image *Image) {
	*image = Image{}

	splitRepoAndTag := func(s string) {
		split := strings.SplitN(s, ":", 2)
		switch len(split) {
		case 1:
			image.Repository = s
		case 2:
			image.Repository = split[0]
			image.Tag = split[1]
		}
		image.Repository = strings.TrimPrefix(image.Repository, "library/")
	}

	parts := strings.SplitN(ref, "/", 2)
	switch {
	case len(parts) == 1: // <repo>[:<tag>]
		splitRepoAndTag(parts[0])
	case strings.ContainsAny(parts[0], ".:"): // <registry>/<repo>[:<tag>]
		image.Registry = parts[0]
		splitRepoAndTag(parts[1])
	default: // <repo/repo>[:<tag]
		splitRepoAndTag(ref)
	}
}

func addCommonReleaseValues(config *Config, options *ExtraValuesOptions) {
	if options.Expose {
		if config.ControlPlane.Service.Spec == nil {
			config.ControlPlane.Service.Spec = map[string]interface{}{}
		}

		config.ControlPlane.Service.Spec["type"] = "LoadBalancer"
	} else if options.NodePort {
		if config.ControlPlane.Service.Spec == nil {
			config.ControlPlane.Service.Spec = map[string]interface{}{}
		}

		config.ControlPlane.Service.Spec["type"] = "NodePort"
	}

	if options.DisableTelemetry {
		config.Telemetry.Enabled = false
	} else if options.InstanceCreatorType != "" {
		config.Telemetry.InstanceCreator = options.InstanceCreatorType
		config.Telemetry.PlatformUserID = options.PlatformUserID
		config.Telemetry.PlatformInstanceID = options.PlatformInstanceID
		config.Telemetry.MachineID = options.MachineID
	}
}
