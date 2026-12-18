package request

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotest.tools/v3/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFailWithStatus(t *testing.T) {
	tests := []struct {
		name            string
		code            int32
		err             error
		expectedMessage string
	}{
		{
			name:            "with error",
			code:            http.StatusInternalServerError,
			err:             errors.New("something went wrong"),
			expectedMessage: "something went wrong",
		},
		{
			name:            "nil error falls back to the status text",
			code:            http.StatusNotFound,
			err:             nil,
			expectedMessage: "Not Found",
		},
		{
			name:            "nil error and unknown code",
			code:            599,
			err:             nil,
			expectedMessage: "unknown error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/apis/metrics.k8s.io/v1beta1/nodes/my-node", nil)

			FailWithStatus(recorder, req, tt.code, tt.err)

			assert.Equal(t, recorder.Code, int(tt.code))

			status := &metav1.Status{}
			assert.NilError(t, json.Unmarshal(recorder.Body.Bytes(), status))
			assert.Equal(t, status.Status, metav1.StatusFailure)
			assert.Equal(t, status.Code, tt.code)
			assert.Equal(t, status.Message, tt.expectedMessage)
		})
	}
}
