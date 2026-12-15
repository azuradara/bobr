package server

import (
	"fmt"
	"net/http"
	"time"
)

func NewStatsHandler(srv *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, `# HELP bobr_uptime_seconds Uptime in seconds
# TYPE bobr_uptime_seconds gauge
bobr_uptime_seconds %.2f
%s`, time.Since(srv.startTime).Seconds(), srv.handler.Metrics())
	}
}
