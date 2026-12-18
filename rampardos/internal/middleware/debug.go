package middleware

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/lenisko/rampardos/internal/services"
)

// debugOut is where request bodies are printed. A test replaces it.
var debugOut io.Writer = os.Stdout

// debugBodyMax caps what the logger reads when nothing in front of it
// (MaxBody) has bounded the body already.
const debugBodyMax = 32 << 20

// DebugRequestBody logs POST/PUT/PATCH request bodies when debug mode is
// enabled at runtime. It exists to show what a consumer sends the render
// routes, so mount it on those, behind MaxBody.
//
// It never logs a request under /admin, wherever it is mounted. Mounted
// on the whole router it printed the login form, username and password,
// to stdout for as long as debug was on; the admin API's bodies are no
// better (an external style's URL may carry an API key). And it ran
// ahead of the login, so with debug on anyone could have 32 MB bodies
// buffered and written to the log on any path.
func DebugRequestBody() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check runtime debug setting
			if services.GlobalRuntimeSettings == nil || !services.GlobalRuntimeSettings.IsDebugEnabled() {
				next.ServeHTTP(w, r)
				return
			}
			if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch {
				next.ServeHTTP(w, r)
				return
			}
			if isAdminPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}

			contentType := r.Header.Get("Content-Type")

			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, debugBodyMax))
			if err != nil {
				// The body is spent, so the handler cannot have it:
				// answer here rather than pass on half a request.
				fmt.Fprintf(debugOut, "[DEBUG] Failed to read request body: %v\n", err)
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "Failed to read request body", http.StatusBadRequest)
				return
			}
			// Restore body for handler
			r.Body = io.NopCloser(bytes.NewReader(body))

			// Log based on content type (not slog, to avoid escaping)
			if strings.Contains(contentType, "multipart/form-data") {
				fmt.Fprintf(debugOut, "[DEBUG] %s %s Content-Type: %s Content-Length: %d (multipart body not logged)\n",
					r.Method, r.URL.Path, contentType, len(body))
			} else {
				fmt.Fprintf(debugOut, "[DEBUG] %s %s\n%s\n", r.Method, r.URL.Path, string(body))
			}

			next.ServeHTTP(w, r)
		})
	}
}

// isAdminPath reports whether path is the admin dashboard or below it.
func isAdminPath(path string) bool {
	return path == "/admin" || strings.HasPrefix(path, "/admin/")
}
