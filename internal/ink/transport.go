//go:build linux || darwin

package ink

import (
	"errors"
	"net/http"

	"github.com/wujinhjun/ink-commons/internal/execution"
)

func terminalRejection(err error) execution.HTTPStatusError {
	var status execution.HTTPStatusError
	if errors.As(err, &status) {
		switch status {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusGone, http.StatusUnprocessableEntity:
			return status
		}
	}
	return 0
}
