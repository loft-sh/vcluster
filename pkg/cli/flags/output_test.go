package flags

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestValidateOutputFormat(t *testing.T) {
	for _, valid := range []string{"", OutputTable, OutputJSON} {
		assert.NilError(t, ValidateOutputFormat(valid))
	}
	for _, invalid := range []string{"yaml", "JSON", "jsno", "wide"} {
		err := ValidateOutputFormat(invalid)
		assert.ErrorContains(t, err, "unsupported output format")
	}
}
