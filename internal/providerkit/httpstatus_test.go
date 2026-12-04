package providerkit

import (
	"net/http"
	"testing"
)

func TestClassifyZoneHTTP(t *testing.T) {
	tests := []struct {
		status int
		want   ZoneProbeAction
	}{
		{http.StatusOK, ZoneFound},
		{http.StatusNotFound, ZoneTryNext},
		{http.StatusUnauthorized, ZoneAbort},
		{http.StatusForbidden, ZoneAbort},
		{http.StatusInternalServerError, ZoneAbort},
		{http.StatusBadRequest, ZoneAbort},
	}
	for _, tt := range tests {
		if got := ClassifyZoneHTTP(tt.status); got != tt.want {
			t.Errorf("ClassifyZoneHTTP(%d)=%v, want %v", tt.status, got, tt.want)
		}
	}
}
