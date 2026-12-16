package models

import "errors"

var (
	ErrInvalidApp         = errors.New("invalid application configuration or replica assignments")
	ErrAppNotFound        = errors.New("application not found")
	ErrSlugTaken          = errors.New("application slug already exists")
	ErrReplicaNode        = errors.New("replica node is not registered")
	ErrSchedulingMode     = errors.New("application scheduling mode cannot be changed")
	ErrDomainTaken        = errors.New("application domain already exists")
	ErrRouteNode          = errors.New("node does not support route coordination and self-fencing")
	ErrRouteChange        = errors.New("domain cannot be changed after routing is enabled")
	ErrAppDeleting        = errors.New("application deletion is in progress")
	ErrPlacementTaken     = errors.New("placement ID is already in use")
	ErrNodeNotFound       = errors.New("node not found")
	ErrSecretsUnavailable = errors.New("application secret encryption is not configured")
	ErrSecretNode         = errors.New("replica node requires a unique token to receive secrets")
	ErrInvalidSecret      = errors.New("invalid or duplicate secret filename, mount path or content")
)
