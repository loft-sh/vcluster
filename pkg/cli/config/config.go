package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/util/osutil"
	homedir "github.com/mitchellh/go-homedir"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	DirName  = ".vcluster"
	FileName = "config.json"

	HelmDriver     DriverType = "helm"
	PlatformDriver DriverType = "platform"
	DockerDriver   DriverType = "docker"
)

var singleConfig *CLI

// New creates a new default config
func New() *CLI {
	return &CLI{
		TelemetryDisabled: false,
		Driver: Driver{
			Type: HelmDriver,
		},
		Platform: Platform{
			TypeMeta: metav1.TypeMeta{
				Kind:       "Config",
				APIVersion: "storage.loft.sh/v1",
			},
		},
	}
}

func (c *CLI) Save() error {
	path := ""
	if c != nil {
		path = c.path
	} else {
		var err error
		path, err = DefaultFilePath()
		if err != nil {
			return err
		}
	}

	return Write(path, c)
}

// ClearPlatform resets the platform section of the config to its default.
// If the driver was set to platform, it is reset to helm since the platform
// is no longer available. Other driver settings (e.g. docker) are preserved.
func (c *CLI) ClearPlatform() error {
	if c == nil || c.path == "" {
		return errors.New("nil config path")
	}
	c.Platform = New().Platform
	if c.Driver.Type == PlatformDriver {
		c.Driver.Type = HelmDriver
	}
	return c.Save()
}

// Read returns the current config by trying to read it from the given config path.
// It returns a new default config if there have been any errors during the read.
func Read(path string, log log.Logger) *CLI {
	if singleConfig == nil {
		var err error
		singleConfig, err = readOrNewConfig(path)
		if err != nil {
			log.Debugf("Failed to load local configuration file: %v", err)
		}
	}
	if singleConfig == nil {
		singleConfig = New()
	}

	singleConfig.path = path

	return singleConfig
}

// Write writes the config content to the provided path.
func Write(path string, c *CLI) error {
	err := os.MkdirAll(filepath.Dir(path), 0755)
	if err != nil {
		return fmt.Errorf("failed to create directory for configuration file, following error occurred: %w", err)
	}

	data, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("failed to transform config into JSON format, following error occurred: %w", err)
	}

	// the config holds platform access keys
	// owner-only, so a config written under sudo must go back to the invoking
	// user or later runs without sudo cannot read it
	err = osutil.WriteFileForInvokingUser(path, data)
	if err != nil {
		return fmt.Errorf("failed to write configuration file, following error occurred: %w", err)
	}

	return nil
}

func PrintDriverInfo(verb string, driver DriverType, log log.Logger) {
	// only print this to stderr
	log = log.ErrorStreamOnly()

	switch driver {
	case HelmDriver:
		log.Infof("Using vCluster driver 'helm' to %s your virtual clusters, which means the vCluster CLI is running helm commands directly", verb)
		log.Info("If you prefer to use the vCluster platform API or Docker instead, use '--driver platform' or '--driver docker', or run 'vcluster use driver platform' or 'vcluster use driver docker' to change the default")
	case PlatformDriver:
		log.Infof("Using vCluster driver 'platform' to %s your virtual clusters, which means the CLI is using the vCluster platform API instead of helm", verb)
		log.Info("If you prefer to use helm or Docker instead, use '--driver helm' or '--driver docker', or run 'vcluster use driver helm' or 'vcluster use driver docker' to change the default")
	case DockerDriver:
		log.Infof("Using vCluster driver 'docker' to %s your virtual clusters, which means the CLI is managing Docker-based virtual clusters locally", verb)
		log.Info("If you prefer to use helm or the vCluster platform API instead, use '--driver helm' or '--driver platform', or run 'vcluster use driver helm' or 'vcluster use driver platform' to change the default")
	}
}

func ParseDriverType(driver string) (DriverType, error) {
	switch driver {
	case "", "helm":
		return HelmDriver, nil
	case "platform":
		return PlatformDriver, nil
	case "docker":
		return DockerDriver, nil
	default:
		return "", fmt.Errorf("invalid driver type: %q, only \"helm\", \"platform\" or \"docker\" are valid", driver)
	}
}

func DefaultFilePath() (string, error) {
	home, err := homedir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, DirName, FileName), nil
}

func readOrNewConfig(path string) (*CLI, error) {
	file, err := os.Open(path)
	if err != nil {
		return New(), fmt.Errorf("failed to load vcluster configuration file from %s, falling back to default configuration, following error occurred: %w", path, err)
	}
	stat, err := file.Stat()
	if err != nil {
		return New(), fmt.Errorf("failed to load vcluster configuration file from %s, falling back to default configuration, following error occurred: %w", path, err)
	}
	if stat.IsDir() {
		return New(), fmt.Errorf("failed to load vcluster configuration file %s, falling back to default configuration, this path is a directory", path)
	}
	defer file.Close()

	bytes, err := io.ReadAll(file)
	if err != nil {
		return New(), err
	}

	c := &CLI{}
	err = json.Unmarshal(bytes, &c)
	if err != nil {
		return New(), fmt.Errorf("failed to unmarshall vcluster configuration from %s file, falling back to default configuration, following error occurred: %w", path, err)
	}

	return c, nil
}
