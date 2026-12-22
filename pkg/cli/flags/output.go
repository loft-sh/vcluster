package flags

import "fmt"

const (
	// OutputTable renders human-readable tables (the default).
	OutputTable = "table"
	// OutputJSON renders machine-readable JSON.
	OutputJSON = "json"
)

// ValidateOutputFormat returns an error unless output is one of the formats
// the list-style commands support. An empty value means the default (table),
// which keeps callers that build command structs directly working. Commands call it before doing any work so
// that a typo such as --output yaml fails instead of silently falling back to
// a table (or, for platform list commands, printing nothing).
func ValidateOutputFormat(output string) error {
	switch output {
	case "", OutputTable, OutputJSON:
		return nil
	default:
		return fmt.Errorf("unsupported output format %q: must be %q or %q", output, OutputTable, OutputJSON)
	}
}
