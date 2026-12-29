package services

// Settings holds runtime capabilities configured while the control plane is wired up,
// before it starts serving requests.
type Settings struct {
	RequireNodeTokens  bool
	BuildRegistry      string
	PublicPortsEnabled bool
}
