package models

import "errors"

// ErrorKind classifies a rule violation so each transport can map it to its own status codes.
type ErrorKind int

const (
	KindInvalid ErrorKind = iota + 1
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindPrecondition
	KindExhausted
	KindAlreadyExists
	KindUnavailable
)

// Error is a rule violation whose message is safe to return to clients.
type Error struct {
	Kind    ErrorKind
	Message string
}

func (e *Error) Error() string { return e.Message }

func NewError(kind ErrorKind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}

var (
	ErrJobNotFound          = errors.New("job run not found")
	ErrJobTransition        = errors.New("job run state does not permit this operation")
	ErrCronNotFound         = errors.New("cron job not found")
	ErrDeploymentNotFound   = errors.New("deployment not found")
	ErrDeploymentActive     = errors.New("a deployment for this application is already active")
	ErrDashboardSetupDone   = errors.New("dashboard setup already complete")
	ErrDashboardUserExists  = errors.New("dashboard user already exists")
	ErrDashboardCredentials = errors.New("invalid username or password")
)
