package certs

import (
	"bytes"
	"strings"
	"testing"

	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/certs"
	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"
)

func TestPrintCertificateInfosEmptyJSON(t *testing.T) {
	tests := []struct {
		name             string
		certificateInfos []certs.Info
	}{
		{
			name:             "nil certificates",
			certificateInfos: nil,
		},
		{
			name:             "empty certificates",
			certificateInfos: []certs.Info{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			logger := log.NewStreamLogger(out, out, logrus.InfoLevel)

			assert.NilError(t, printCertificateInfos(tt.certificateInfos, "json", logger))
			assert.Equal(t, strings.TrimSpace(out.String()), "[]")
		})
	}
}
