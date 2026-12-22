package list

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/loft-sh/log"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"gotest.tools/v3/assert"
)

func TestPrintData(t *testing.T) {
	headers := []string{"Project"}
	items := []map[string]string{
		{"Name": "test-project1"},
		{"Name": "test-project2"},
	}

	tmpFile, err := os.CreateTemp("", "printdata_*.log")
	assert.NilError(t, err)
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	logger := log.NewStreamLogger(tmpFile, tmpFile, logrus.InfoLevel)

	t.Run("JSON Output", func(t *testing.T) {
		assert.NilError(t, tmpFile.Truncate(0))
		_, err := tmpFile.Seek(0, 0)
		assert.NilError(t, err)

		err = PrintData(logger, "json", headers, items, func(item map[string]string) []string {
			return []string{item["Name"]}
		})
		assert.NilError(t, err)

		content, err := os.ReadFile(tmpFile.Name())
		assert.NilError(t, err)

		var actual []map[string]string
		err = json.Unmarshal(content, &actual)
		assert.NilError(t, err)

		expected := []map[string]string{
			{"Project": "test-project1"},
			{"Project": "test-project2"},
		}

		assert.DeepEqual(t, actual, expected)
	})

	t.Run("Table Output", func(t *testing.T) {
		assert.NilError(t, tmpFile.Truncate(0))
		_, err := tmpFile.Seek(0, 0)
		assert.NilError(t, err)

		err = PrintData(logger, "table", headers, items, func(item map[string]string) []string {
			return []string{item["Name"]}
		})
		assert.NilError(t, err)

		lines := readLines(t, tmpFile.Name())
		assert.Assert(t, len(lines) >= 4, "expected at least 4 lines, got %d", len(lines))

		// Strip empty lines if any
		nonEmpty := filterNonEmpty(lines)

		header := strings.ToLower(strings.TrimSpace(nonEmpty[0]))
		assert.Assert(t, strings.Contains(header, "project"), "expected header to contain 'project', got: %q", nonEmpty[0])

		// Check the values exist in the expected rows
		assert.Assert(t, strings.Contains(nonEmpty[2], "test-project1"))
		assert.Assert(t, strings.Contains(nonEmpty[3], "test-project2"))
	})
}

func TestPrintDataEmptyJSONIsArray(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "printdata_empty_*.log")
	assert.NilError(t, err)
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()
	logger := log.NewStreamLogger(tmpFile, tmpFile, logrus.InfoLevel)

	err = PrintData(logger, "json", []string{"Project"}, []map[string]string{}, func(item map[string]string) []string {
		return []string{item["Name"]}
	})
	assert.NilError(t, err)

	content, err := os.ReadFile(tmpFile.Name())
	assert.NilError(t, err)
	assert.Equal(t, strings.TrimSpace(string(content)), "[]")
}

func TestPrintDataRejectsUnknownFormat(t *testing.T) {
	logger := log.NewStreamLogger(os.Stdout, os.Stderr, logrus.InfoLevel)
	err := PrintData(logger, "yaml", []string{"Project"}, []map[string]string{{"Name": "p"}}, func(item map[string]string) []string {
		return []string{item["Name"]}
	})
	assert.ErrorContains(t, err, "unsupported output format")
}

func TestPrintRowsJSON(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "printrows_*.log")
	assert.NilError(t, err)
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()
	logger := log.NewStreamLogger(tmpFile, tmpFile, logrus.InfoLevel)

	rows := [][]string{{"c1", "3d"}, {"c2", "5h"}}
	assert.NilError(t, PrintRows(logger, "json", []string{"Cluster", "Age"}, rows))

	content, err := os.ReadFile(tmpFile.Name())
	assert.NilError(t, err)
	var actual []map[string]string
	assert.NilError(t, json.Unmarshal(content, &actual))
	assert.DeepEqual(t, actual, []map[string]string{
		{"Cluster": "c1", "Age": "3d"},
		{"Cluster": "c2", "Age": "5h"},
	})
}

func TestOutputFlagRegisteredOnAllListCommands(t *testing.T) {
	globalFlags := &flags.GlobalFlags{}
	for _, c := range []*cobra.Command{
		newClustersCmd(globalFlags),
		newTeamsCmd(globalFlags),
		newNamespacesCmd(globalFlags),
		newSecretsCmd(globalFlags),
		newProjectsCmd(globalFlags),
	} {
		assert.Assert(t, c.Flags().Lookup("output") != nil, "%s has no --output flag", c.Name())
	}
}

func filterNonEmpty(lines []string) []string {
	var out []string
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// readLines reads all lines from a file and returns them as a slice
func readLines(t *testing.T, path string) []string {
	file, err := os.Open(path)
	assert.NilError(t, err)
	defer file.Close()

	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	assert.NilError(t, scanner.Err())
	return lines
}
