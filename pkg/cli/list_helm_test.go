package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/cli/find"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	"github.com/loft-sh/vcluster/pkg/platform"
	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"
)

func TestListEmptyJSONOutput(t *testing.T) {
	tests := []struct {
		name   string
		output any
	}{
		{
			name:   "helm driver without vClusters",
			output: ossToVClusters(nil, "my-context"),
		},
		{
			name:   "helm driver with empty vClusters",
			output: ossToVClusters([]find.VCluster{}, "my-context"),
		},
		{
			name:   "platform driver without vClusters",
			output: proToVClusters(nil, "my-context"),
		},
		{
			name:   "platform driver with empty vClusters",
			output: proToVClusters([]*platform.VirtualClusterInstanceProject{}, "my-context"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.output)
			assert.NilError(t, err)
			assert.Equal(t, string(got), "[]")
		})
	}
}

func TestListEmptyJSONPrint(t *testing.T) {
	out := &bytes.Buffer{}
	logger := log.NewStreamLogger(out, out, logrus.InfoLevel)
	opts := &ListOptions{Output: "json"}

	assert.NilError(t, printVClusters(context.Background(), opts, ossToVClusters(nil, "my-context"), &flags.GlobalFlags{}, logger))
	assert.Equal(t, strings.TrimSpace(out.String()), "[]")

	out.Reset()
	assert.NilError(t, printProVClusters(context.Background(), opts, proToVClusters(nil, "my-context"), &flags.GlobalFlags{}, logger))
	assert.Equal(t, strings.TrimSpace(out.String()), "[]")
}
