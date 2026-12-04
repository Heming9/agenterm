package protocol

import "net/http"

const (
	ErrorCodeHeader = "X-Agenterm-Error-Code"

	InvalidRequest            = "invalid_request"
	InvalidClientIP           = "invalid_client_ip"
	Unauthorized              = "unauthorized"
	InvalidInvitation         = "invalid_invitation"
	InvitationExpired         = "invitation_expired"
	AuthRateLimited           = "auth_rate_limited"
	RateLimited               = "rate_limited"
	ConnectionLimitReached    = "connection_limit_reached"
	TemporaryModeRequired     = "temporary_mode_required"
	ClientVersionIncompatible = "client_version_incompatible"
	RuntimeIncompatible       = "runtime_incompatible"
	RuntimeUnavailable        = "runtime_unavailable"
	RuntimeSettingsConflict   = "runtime_settings_conflict"
	TargetRequired            = "target_required"
	ClientNotFound            = "client_not_found"
	ClientDisconnected        = "client_disconnected"
	ClientClosed              = "client_closed"
	CapabilityUnsupported     = "capability_unsupported"
	RequestQueueFull          = "request_queue_full"
	DuplicateRequest          = "duplicate_request"
	RequestCanceled           = "request_canceled"
	RequestTimeout            = "request_timeout"
	InvalidResponse           = "invalid_response"
	ClientOperationFailed     = "client_operation_failed"
	SessionNotFound           = "session_not_found"
	SessionExists             = "session_exists"
	SessionBusy               = "session_busy"
	SessionClosed             = "session_closed"
	SessionLimitReached       = "session_limit_reached"
	SessionCommandChanged     = "session_command_changed"
	NoCommandRunning          = "no_command_running"
	InvalidCursor             = "invalid_cursor"
	P2PRoomLimitReached       = "p2p_room_limit_reached"
	P2PComponentsUnavailable  = "p2p_components_unavailable"
	P2PInitializing           = "p2p_initializing"
	P2PBootstrapFailed        = "p2p_bootstrap_failed"
	P2PInvalidSignal          = "p2p_invalid_signal"
	P2PWrongRole              = "p2p_wrong_role"
	P2PSignalConflict         = "p2p_signal_conflict"
	P2POperationFailed        = "p2p_operation_failed"
	P2PTransferFailed         = "p2p_transfer_failed"
	P2PTransferBusy           = "p2p_transfer_busy"
	InstallerUnavailable      = "installer_unavailable"
	NotFound                  = "not_found"
	MethodNotAllowed          = "method_not_allowed"
	Forbidden                 = "forbidden"
	Conflict                  = "conflict"
	PayloadTooLarge           = "payload_too_large"
	ServiceUnavailable        = "service_unavailable"
	InternalError             = "internal_error"
	NetworkError              = "network_error"
	TLSHandshakeFailed        = "tls_handshake_failed"
	ClientAlreadyConnected    = "client_already_connected"
	LocalStorageError         = "local_storage_error"
)

// StatusForError returns zero for unknown or CLI-only codes.
func StatusForError(code string) int {
	switch code {
	case InvalidRequest, InvalidClientIP, TargetRequired, InvalidCursor, P2PInvalidSignal:
		return http.StatusBadRequest
	case Unauthorized, InvalidInvitation:
		return http.StatusUnauthorized
	case Forbidden, TemporaryModeRequired, P2PWrongRole:
		return http.StatusForbidden
	case NotFound, ClientNotFound, SessionNotFound:
		return http.StatusNotFound
	case MethodNotAllowed:
		return http.StatusMethodNotAllowed
	case RequestTimeout:
		return http.StatusRequestTimeout
	case Conflict, RuntimeSettingsConflict, ClientClosed, DuplicateRequest, SessionExists, SessionBusy,
		SessionClosed, SessionCommandChanged, NoCommandRunning, P2PSignalConflict, P2PTransferBusy:
		return http.StatusConflict
	case InvitationExpired, ClientDisconnected:
		return http.StatusGone
	case PayloadTooLarge:
		return http.StatusRequestEntityTooLarge
	case CapabilityUnsupported:
		return http.StatusUnprocessableEntity
	case ClientVersionIncompatible, RuntimeIncompatible:
		return http.StatusUpgradeRequired
	case AuthRateLimited, RateLimited, ConnectionLimitReached, SessionLimitReached, RequestQueueFull, P2PRoomLimitReached:
		return http.StatusTooManyRequests
	case InvalidResponse, TLSHandshakeFailed:
		return http.StatusBadGateway
	case RuntimeUnavailable, ServiceUnavailable, P2PComponentsUnavailable, P2PInitializing, InstallerUnavailable, NetworkError:
		return http.StatusServiceUnavailable
	case RequestCanceled:
		return http.StatusRequestTimeout
	case InternalError, ClientOperationFailed, P2PBootstrapFailed, P2POperationFailed, P2PTransferFailed:
		return http.StatusInternalServerError
	default:
		return 0
	}
}

// ErrorForStatus classifies failures from infrastructure and older peers that
// only supply a status. Agenterm handlers assign more specific reasons at source.
func ErrorForStatus(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return InvalidRequest
	case http.StatusUnauthorized:
		return Unauthorized
	case http.StatusForbidden:
		return Forbidden
	case http.StatusNotFound:
		return NotFound
	case http.StatusMethodNotAllowed:
		return MethodNotAllowed
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return RequestTimeout
	case http.StatusConflict:
		return Conflict
	case http.StatusRequestEntityTooLarge:
		return PayloadTooLarge
	case http.StatusTooManyRequests:
		return RateLimited
	case http.StatusBadGateway:
		return InvalidResponse
	case http.StatusServiceUnavailable:
		return ServiceUnavailable
	}
	if status >= 500 {
		return InternalError
	}
	return InvalidRequest
}
