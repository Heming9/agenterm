package service

import (
	"agenterm/internal/i18n"
	"agenterm/internal/protocol"
	"context"
	"errors"
	"net/http"
	"strconv"
)

type controlError struct {
	Status     int    `json:"status"`
	Message    string `json:"message"`
	Code       string `json:"code,omitempty"`
	RetryAfter int    `json:"retry_after,omitempty"`
	Allow      string `json:"allow,omitempty"`
	cause      error
}

func (e *controlError) Error() string { return e.Message }
func (e *controlError) Unwrap() error { return e.cause }

func errorWithCode(code, message string) *controlError {
	return &controlError{Status: protocol.StatusForError(code), Code: code, Message: message}
}

func localizedError(code, key string, args ...any) *controlError {
	return errorWithCode(code, i18n.NewError(key, args...).Error())
}

func methodNotAllowed(allow string) *controlError {
	failure := localizedError(protocol.MethodNotAllowed, "method.not.allowed")
	failure.Allow = allow
	return failure
}

func authControlError(status int, err error) *controlError {
	failure := &controlError{Status: status, Code: protocol.ErrorForStatus(status), Message: err.Error()}
	if status == http.StatusBadRequest {
		failure.Code = protocol.InvalidClientIP
	}
	var wait *authWaitError
	if errors.As(err, &wait) {
		failure.Code = protocol.AuthRateLimited
		failure.RetryAfter = retrySeconds(wait.wait)
	}
	return failure
}

// Public errors preserve the status and safe message assigned by Agenterm.
func publicControlError(err error) *controlError {
	var compatibility *runtimeCompatibilityError
	if errors.As(err, &compatibility) {
		return errorWithCode(protocol.RuntimeIncompatible, "Agenterm runtime protocol is incompatible")
	}
	var failure *controlError
	if errors.As(err, &failure) {
		copy := *failure
		if copy.Code == "" {
			copy.Code = protocol.ErrorForStatus(copy.Status)
		}
		// A wrapper can provide context without losing the underlying reason.
		copy.Message = err.Error()
		return &copy
	}
	switch {
	case errors.Is(err, context.Canceled):
		return errorWithCode(protocol.RequestCanceled, "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return errorWithCode(protocol.RequestTimeout, "request timed out")
	default:
		return errorWithCode(protocol.InternalError, http.StatusText(http.StatusInternalServerError))
	}
}

func writeControlError(w http.ResponseWriter, err error) {
	failure := publicControlError(err)
	h := w.Header()
	h.Set(protocol.ErrorCodeHeader, failure.Code)
	h.Set("Cache-Control", "no-store")
	if failure.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(failure.RetryAfter))
	}
	if failure.Allow != "" {
		h.Set("Allow", failure.Allow)
	}
	if failure.Status == http.StatusUnauthorized {
		h.Set("WWW-Authenticate", `Bearer realm="agenterm"`)
	}
	http.Error(w, failure.Message, failure.Status)
}

func writeStatusError(w http.ResponseWriter, status int, message string) {
	writeControlError(w, &controlError{Status: status, Code: protocol.ErrorForStatus(status), Message: message})
}

func writeNotFound(w http.ResponseWriter) {
	writeStatusError(w, http.StatusNotFound, "404 page not found")
}

func failBecause(code, message string, cause error) *controlError {
	failure := errorWithCode(code, message)
	failure.cause = cause
	return failure
}

func invalidRuntimeResponse(err error) *controlError {
	return failBecause(protocol.InvalidResponse, "invalid Agenterm runtime response", err)
}

func invalidRequestBody(err error) *controlError {
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		return errorWithCode(protocol.PayloadTooLarge, "request body too large")
	}
	return failBecause(protocol.InvalidRequest, "invalid request body", err)
}

func legacyControlError(method string, failure *controlError) {
	failure.Code = protocol.ErrorForStatus(failure.Status)
	if failure.Status == http.StatusUnauthorized && method == "invitation" {
		failure.Code = protocol.InvalidInvitation
	}
	if failure.Status == http.StatusTooManyRequests && (method == "authenticate" || method == "invitation") {
		failure.Code = protocol.AuthRateLimited
		if failure.RetryAfter == 0 {
			failure.RetryAfter = 300
		}
	}
	if failure.Status == http.StatusTooManyRequests && method == "create" {
		failure.Code = protocol.ConnectionLimitReached
	}
}
