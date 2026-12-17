package analysis

import "context"

// Locations use physical lines in the reviewed tree, never positions supplied
// by a source mapping directive. A zero destination means the call is open.
type Location struct {
	Path string
	Line int
}

type Binding struct {
	Site, Target Location
	Name         string
	Defaults     []string
	Dynamic      bool
}

type Bindings struct {
	Functions map[Location]bool
	Calls     []Binding
	Partial   bool
	Symbols   []TypedSymbol
}

// Symbol IDs are local to one compiler invocation. An expression can have
// a known type even when the compiler supplies no declaration ID.
type TypedSymbol struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"` // zero-based UTF-16, as in the browser
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	ID     int    `json:"id,omitempty"`
	TypeID int    `json:"typeID,omitempty"` // local declaration of the exact value type
	Decl   bool   `json:"decl,omitempty"`
	Call   bool   `json:"call,omitempty"`
}

type Sources struct {
	Partial bool
	Files   map[string][]byte
	// An optional compiler service supplied by the local host. The adapter
	// has no access to the checkout or the process environment.
	Compile func(context.Context, map[string][]byte) ([]byte, bool)
}

type Resolver struct {
	Name               string
	Manifest           string
	Compiler           string // empty for an in-process resolver
	MaxFiles, MaxBytes int
	Resolve            func(context.Context, Sources) Bindings
}
