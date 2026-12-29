package nntp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/Trifocals3537/tessarr/internal/nntp/yenc"
)

// Error types for NNTP operations
type ErrorType int

const (
	ErrorTypeUnknown ErrorType = iota
	ErrorTypeConnection
	ErrorTypeAuthentication
	ErrorTypeTimeout
	ErrorTypeArticleNotFound
	ErrorTypeGroupNotFound
	ErrorTypePermissionDenied
	ErrorTypeServerBusy
	ErrorTypeInvalidCommand
	ErrorTypeProtocol
	ErrorTypeYencDecode
	ErrorTypeNoAvailableConnection
	ErrorTypeDestinationWrite
)

// Error represents an NNTP-specific error
type Error struct {
	Type          ErrorType
	Code          int                      // NNTP response code
	Message       string                   // Error message
	Err           error                    // Underlying error
	ArticleReason ArticleUnavailableReason // Safe reason for ErrorTypeArticleNotFound
}

// ArticleUnavailableReason refines the existing failover category: not all
// unusable articles are absent. Only these allowlisted values may enter
// diagnostics; provider messages and article identifiers are not reasons.
type ArticleUnavailableReason string

const (
	ArticleAbsent           ArticleUnavailableReason = "provider_absent"
	ArticleInvalidGeometry  ArticleUnavailableReason = "invalid_yenc_geometry"
	ArticleEmptyBody        ArticleUnavailableReason = "empty_decoded_body"
	ArticleIncompleteBody   ArticleUnavailableReason = "incomplete_decoded_body"
	ArticleInvalidPayload   ArticleUnavailableReason = "invalid_yenc_payload"
	ArticleInvalidData      ArticleUnavailableReason = "invalid_article_data"
	ArticleMixedUnavailable ArticleUnavailableReason = "mixed_unavailable"
	ArticleUnknownReason    ArticleUnavailableReason = "unclassified_unavailable"
)

func (r ArticleUnavailableReason) InvalidData() bool {
	switch r {
	case ArticleInvalidGeometry, ArticleEmptyBody, ArticleIncompleteBody, ArticleInvalidPayload, ArticleInvalidData:
		return true
	default:
		return false
	}
}

// articleUnavailableSummary retains the last causal error and the aggregate
// reason after all providers/backbones have been covered.
type articleUnavailableSummary struct {
	reason ArticleUnavailableReason
	cause  error
}

func (e *articleUnavailableSummary) Error() string { return e.cause.Error() }
func (e *articleUnavailableSummary) Unwrap() error { return e.cause }

func ArticleUnavailableReasonOf(err error) ArticleUnavailableReason {
	if !IsArticleNotFoundError(err) {
		return ""
	}
	var summary *articleUnavailableSummary
	if errors.As(err, &summary) {
		return summary.reason
	}
	var typed *Error
	if errors.As(err, &typed) {
		switch typed.ArticleReason {
		case ArticleAbsent, ArticleInvalidGeometry, ArticleEmptyBody, ArticleIncompleteBody,
			ArticleInvalidPayload, ArticleInvalidData, ArticleMixedUnavailable, ArticleUnknownReason:
			return typed.ArticleReason
		}
		if typed.Code == 423 || typed.Code == 430 {
			return ArticleAbsent
		}
	}
	return ArticleUnknownReason
}

func mergeArticleUnavailableReasons(previous, current ArticleUnavailableReason) ArticleUnavailableReason {
	if previous == "" || previous == current {
		return current
	}
	if previous.InvalidData() && current.InvalidData() {
		return ArticleInvalidData
	}
	return ArticleMixedUnavailable
}

func (e *Error) Error() string {
	// Local filesystem errors can include the full cache path. Keep the
	// underlying error for errors.Is/As without formatting it into logs.
	if e.Err != nil && e.Type != ErrorTypeDestinationWrite {
		return fmt.Sprintf("NNTP %s (code %d): %s - %v", e.Type.String(), e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("NNTP %s (code %d): %s", e.Type.String(), e.Code, e.Message)
}

func (e *Error) Unwrap() error {
	return e.Err
}

func (e *Error) Is(target error) bool {
	var t *Error
	if errors.As(target, &t) {
		return e.Type == t.Type
	}
	return false
}

// IsRetryable returns true if the error might be resolved by retrying
func (e *Error) IsRetryable() bool {
	switch e.Type {
	case ErrorTypeConnection, ErrorTypeTimeout, ErrorTypeServerBusy:
		return true
	case ErrorTypeArticleNotFound, ErrorTypeGroupNotFound, ErrorTypePermissionDenied, ErrorTypeAuthentication:
		return false
	default:
		return false
	}
}

// ShouldStopParsing returns true if this error should stop the entire parsing process
func (e *Error) ShouldStopParsing() bool {
	switch e.Type {
	case ErrorTypeAuthentication, ErrorTypePermissionDenied:
		return true // Critical auth issues
	case ErrorTypeConnection:
		return false // Can continue with other connections
	case ErrorTypeArticleNotFound:
		return false // Can continue searching for other articles
	case ErrorTypeServerBusy:
		return false // Temporary issue
	default:
		return false
	}
}

func (et ErrorType) String() string {
	switch et {
	case ErrorTypeConnection:
		return "CONNECTION"
	case ErrorTypeAuthentication:
		return "AUTHENTICATION"
	case ErrorTypeTimeout:
		return "TIMEOUT"
	case ErrorTypeArticleNotFound:
		return "ARTICLE_NOT_FOUND"
	case ErrorTypeGroupNotFound:
		return "GROUP_NOT_FOUND"
	case ErrorTypePermissionDenied:
		return "PERMISSION_DENIED"
	case ErrorTypeServerBusy:
		return "SERVER_BUSY"
	case ErrorTypeInvalidCommand:
		return "INVALID_COMMAND"
	case ErrorTypeProtocol:
		return "PROTOCOL"
	case ErrorTypeYencDecode:
		return "YENC_DECODE"
	case ErrorTypeDestinationWrite:
		return "DESTINATION_WRITE"
	default:
		return "UNKNOWN"
	}
}

// Helper functions to create specific errors
func NewConnectionError(err error) *Error {
	return &Error{
		Type:    ErrorTypeConnection,
		Message: "connection failed",
		Err:     err,
	}
}

func NewTimeoutError(err error) *Error {
	return &Error{
		Type:    ErrorTypeTimeout,
		Message: "operation timed out",
		Err:     err,
	}
}

func NewProtocolError(code int, message string) *Error {
	return &Error{
		Type:    ErrorTypeProtocol,
		Code:    code,
		Message: message,
	}
}

func NewYencDecodeError(err error) *Error {
	return &Error{
		Type:    ErrorTypeYencDecode,
		Message: "yEnc decode failed",
		Err:     err,
	}
}

func NewDestinationWriteError(err error) *Error {
	return &Error{Type: ErrorTypeDestinationWrite, Message: "article destination write failed", Err: err}
}

// A failed transfer can leave body bytes or the terminator unread. Never
// return that connection to the pool, even when another provider succeeds.
func (c *Connection) transferError(message string, err error) error {
	_ = c.Close()
	if IsDestinationWriteError(err) {
		return err
	}
	if errors.Is(err, yenc.ErrInvalidPayload) {
		return &Error{Type: ErrorTypeArticleNotFound, ArticleReason: ArticleInvalidPayload, Message: "invalid article payload", Err: err}
	}
	wrapped := fmt.Errorf("%s: %w", message, err)
	switch {
	case isTimeoutLike(err):
		return NewTimeoutError(wrapped)
	case isConnectionLike(err):
		return NewConnectionError(wrapped)
	default:
		return NewYencDecodeError(wrapped)
	}
}

func isTimeoutLike(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isConnectionLike(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "unexpected eof")
}

// classifyNNTPError classifies an NNTP response code into an error type
func classifyNNTPError(code int, message string) *Error {
	switch {
	case code == 430 || code == 423:
		return &Error{Type: ErrorTypeArticleNotFound, Code: code, Message: message}
	case code == 411:
		return &Error{Type: ErrorTypeGroupNotFound, Code: code, Message: message}
	case code == 502:
		return &Error{Type: ErrorTypePermissionDenied, Code: code, Message: message}
	case code == 503:
		// 503 = "Service temporarily unavailable" — transient, not a permission failure
		return &Error{Type: ErrorTypeServerBusy, Code: code, Message: message}
	case code == 481 || code == 482:
		return &Error{Type: ErrorTypeAuthentication, Code: code, Message: message}
	case code == 400:
		return &Error{Type: ErrorTypeServerBusy, Code: code, Message: message}
	case code == 500 || code == 501:
		return &Error{Type: ErrorTypeInvalidCommand, Code: code, Message: message}
	case code >= 400:
		return &Error{Type: ErrorTypeProtocol, Code: code, Message: message}
	default:
		return &Error{Type: ErrorTypeUnknown, Code: code, Message: message}
	}
}

func IsDestinationWriteError(err error) bool {
	var typed *Error
	return errors.As(err, &typed) && typed.Type == ErrorTypeDestinationWrite
}

func IsArticleNotFoundError(err error) bool {
	var nntpErr *Error
	if errors.As(err, &nntpErr) {
		return nntpErr.Type == ErrorTypeArticleNotFound
	}
	return false
}

func IsAuthenticationError(err error) bool {
	var nntpErr *Error
	if errors.As(err, &nntpErr) {
		return nntpErr.Type == ErrorTypeAuthentication
	}
	return false
}

func IsRetryableError(err error) bool {
	var nntpErr *Error
	if errors.As(err, &nntpErr) {
		return nntpErr.IsRetryable()
	}
	return false
}
