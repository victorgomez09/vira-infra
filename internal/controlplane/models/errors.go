package models

import "errors"

var (
	ErrInvalidApp         = errors.New("invalid application configuration or replica assignments")
	ErrAppNotFound        = errors.New("application not found")
	ErrAppVersionConflict = errors.New("application changed since deployment was submitted")
	ErrSlugTaken          = errors.New("application slug already exists")
	ErrInternalNameTaken  = errors.New("internal service name already exists")
	ErrReplicaNode        = errors.New("replica node is not registered")
	ErrSchedulingMode     = errors.New("application scheduling mode cannot be changed")
	ErrDomainTaken        = errors.New("application domain already exists")
	ErrPublicPortTaken    = errors.New("public port and protocol already assigned")
	ErrTransportChange    = errors.New("transport and health port cannot change after creation")
	ErrL4Node             = errors.New("node does not support L4 services")
	ErrRouteNode          = errors.New("node does not support route coordination and self-fencing")
	ErrRouteChange        = errors.New("public route cannot be removed or public port changed after routing is enabled")
	ErrAppDeleting        = errors.New("application deletion is in progress")
	ErrAppMigrationActive = errors.New("application has an active or uncertain migration")
	ErrPlacementTaken     = errors.New("placement ID is already in use")
	ErrNodeNotFound       = errors.New("node not found")
	ErrSecretsUnavailable = errors.New("application secret encryption is not configured")
	ErrSecretNode         = errors.New("replica node requires a unique token to receive secrets")
	ErrInvalidSecret      = errors.New("invalid or duplicate secret filename, mount path or content")
)
