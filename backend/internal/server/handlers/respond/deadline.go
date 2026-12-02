package respond

import (
	"net/http"
	"time"
)

// BufferWriteDeadline moves the write budget past the work needed to produce
// a buffered response. Call before the listener deadline can expire.
func BufferWriteDeadline(w http.ResponseWriter, timeout time.Duration) http.ResponseWriter {
	if timeout <= 0 {
		return w
	}
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Time{}); err != nil {
		return w
	}
	return &bufferedWriter{ResponseWriter: w, controller: controller, timeout: timeout}
}

type bufferedWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
}

func (w *bufferedWriter) start() {
	if w.timeout > 0 {
		_ = w.controller.SetWriteDeadline(time.Now().Add(w.timeout))
		w.timeout = 0
	}
}

func (w *bufferedWriter) WriteHeader(status int) {
	if status >= 200 {
		w.start()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *bufferedWriter) Write(body []byte) (int, error) {
	w.start()
	return w.ResponseWriter.Write(body)
}
