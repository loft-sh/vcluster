package certs

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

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

// Certificates must survive the JSON output path unchanged, so that a guard or
// refactor that blanks real output is caught here and not by a user.
func TestPrintCertificateInfosPopulatedJSON(t *testing.T) {
	want := []certs.Info{
		{
			Filename:   "apiserver.crt",
			Subject:    "kube-apiserver",
			Issuer:     "kubernetes",
			ExpiryTime: time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC),
			Status:     "OK",
		},
		{
			Filename:   "etcd/server.crt",
			Subject:    "etcd",
			Issuer:     "etcd-ca",
			ExpiryTime: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC),
			Status:     "EXPIRED",
		},
	}

	out := &bytes.Buffer{}
	logger := log.NewStreamLogger(out, out, logrus.InfoLevel)
	assert.NilError(t, printCertificateInfos(want, "json", logger))

	var got []certs.Info
	assert.NilError(t, json.Unmarshal(out.Bytes(), &got))
	assert.DeepEqual(t, got, want)
}
