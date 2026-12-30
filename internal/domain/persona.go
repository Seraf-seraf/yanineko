package domain

// Persona describes the character, independent of a message's speaker role.
type Persona struct {
	ID      string
	SelfID  string
	Subject string
	Aliases []string
	Summary string
}
