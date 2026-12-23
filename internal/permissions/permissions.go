// Package permissions compares declarations in two immutable files. Each reader
// defines its own rule identity and risk semantics. No cloud API is consulted.
package permissions

import (
	"cmp"
	"path"
	"slices"
	"strings"
)

type Snapshot struct {
	Platform string
	Rules    map[string]Rule
	// Unknown declarations are scoped so an unreadable statement never
	// looks like a removed deny and independent statements still compare.
	Unknown    map[string]bool
	Jobs       map[string]int
	Identities map[string]bool
	Edges      map[string]int
	Opaque     map[string][]string
}

// Label identifies the affected capability or resource. Value describes the
// declaration there. Keep the line outside the comparison so moves are quiet.
type Rule struct {
	Label, Value string
	Line         int
	Level        string
	Broad        bool
	IAM          iamScope
	Inherited    bool
	HelperLine   int
	Definition   string
	Grant        *Assignment `json:",omitempty"`
}

type Change struct {
	Platform      string             `json:"platform"`
	Title         string             `json:"title"`
	Detail        string             `json:"detail"`
	High          bool               `json:"high,omitempty"`
	Cases         []Case             `json:"cases,omitempty"`
	Actions       *PatternComparison `json:"actions,omitempty"`
	Lambda        *LambdaChange      `json:"lambda,omitempty"`
	Resources     *PatternComparison `json:"resources,omitempty"`
	Before, After Rule               `json:"-"`
}

type Case struct {
	Actor  string `json:"actor"`
	Before string `json:"before"`
	After  string `json:"after"`
}

const (
	iam          = "AWS IAM"
	actions      = "GitHub Actions"
	firestore    = "Cloud Firestore"
	storage      = "Firebase Storage"
	realtime     = "Firebase Realtime Database"
	android      = "Android"
	entitlements = "Apple entitlements"
	privacy      = "Apple privacy"
	extension    = "Browser extension"
)

// Format is a cheap path dispatch. Content checks happen after first paint.
// An empty platform on successful parse means an unrelated file.
type Format string

var readers = map[Format]func([]byte) (Snapshot, bool){
	"json":         readJSON,
	"terraform":    readTerraform,
	"sql":          readSQL,
	"template":     readTemplate,
	"rules":        readRules,
	"workflow":     readWorkflow,
	"android":      readAndroid,
	"entitlements": func(data []byte) (Snapshot, bool) { return readPlist(data, entitlements) },
	"privacy":      func(data []byte) (Snapshot, bool) { return readPlist(data, privacy) },
}

func Detect(name string) Format {
	switch path.Base(name) {
	case "AndroidManifest.xml":
		return "android"
	case "Info.plist":
		return "privacy"
	case "Contents.json":
		// Xcode writes one descriptor per asset, including nested groups.
		if strings.Contains(name, ".xcassets/") {
			return ""
		}
	}
	switch path.Ext(name) {
	case ".tf", ".tofu":
		return "terraform"
	case ".sql":
		return "sql"
	case ".json":
		return "json"
	case ".rules":
		return "rules"
	case ".entitlements":
		return "entitlements"
	case ".yml", ".yaml", ".template":
		if path.Dir(name) == ".github/workflows" {
			return "workflow"
		}
		return "template"
	}
	return ""
}

const MaxBytes = 512 << 10

func (f Format) Read(data []byte) (Snapshot, bool) {
	read := readers[f]
	if read == nil || data == nil || len(data) > MaxBytes {
		return Snapshot{}, false
	}
	return read(data)
}

func snapshot(platform string) Snapshot {
	s := Snapshot{Platform: platform, Rules: make(map[string]Rule), Unknown: make(map[string]bool)}
	if platform == iam || platform == kubernetes || platform == postgres {
		s.Opaque = make(map[string][]string)
	}
	return s
}

func (s Snapshot) add(key string, r Rule) bool {
	if _, exists := s.Rules[key]; exists || len(s.Rules) >= 2048 || len(key) > 4096 || len(r.Label)+len(r.Value) > 4096 {
		return false
	}
	s.Rules[key] = r
	return true
}

// An unreadable anonymous statement might be any unmatched statement
// within its policy, including when several declarations changed at once.
// Unchanged opaque neighbors do not hide unrelated additions or deletions.
func (s Snapshot) unavailable(key string, r Rule, other Snapshot) bool {
	if s.Unknown["owner:"+r.IAM.Owner] {
		return true
	}
	if strings.HasPrefix(key, "old:") || strings.HasPrefix(key, "new:") || strings.HasPrefix(key, "anonymous:") {
		key = "anonymous:" + r.IAM.Owner
		if len(s.Opaque[key]) != 0 && slices.Equal(s.Opaque[key], other.Opaque[key]) {
			return false
		}
	}
	return s.Unknown[key]
}

func Compare(before, after Snapshot) []Change {
	if before.Platform != after.Platform && before.Platform != "" && after.Platform != "" {
		return append(Compare(Snapshot{}, after), Compare(before, Snapshot{})...)
	}
	platform := cmp.Or(after.Platform, before.Platform)
	switch platform {
	case iam, kubernetes:
		before, after = matchStatements(before, after)
	case firestore, storage:
		before, after = splitOperations(before, after), splitOperations(after, before)
	case actions:
		before, after = withInheritedJobs(before, after), withInheritedJobs(after, before)
	case postgres:
		before, after = withUnreadSQL(before, after), withUnreadSQL(after, before)
	}
	var out []Change
	add := func(a, b Rule) {
		if a.Value == b.Value && a.Definition == b.Definition && (a.Label == b.Label || platform == iam) {
			return
		}
		c := Change{Platform: platform, Before: a, After: b}
		switch platform {
		case iam:
			c.iamChange()
		case actions:
			c.tokenChange(before, after)
		case kubernetes, googleIAM, azureRBAC, postgres, infrastructure:
			c.assignmentChange()
		case firestore, storage, realtime:
			c.firebaseChange()
		default:
			c.declarationChange()
		}
		out = append(out, c)
	}
	for key, b := range after.Rules {
		if before.Rules[key].Line == 0 && before.unavailable(key, b, after) {
			continue
		}
		add(before.Rules[key], b)
	}
	for key, a := range before.Rules {
		// Deleting the entire identity does not leave an uncapped identity, nor
		// one that is free of the denies written inside it.
		if a.IAM.Kind == "boundary" && !after.Identities[a.Label] {
			continue
		}
		if owner, _, _ := strings.Cut(strings.TrimSuffix(a.IAM.Owner, " trust"), "/"); a.Level == "Deny" && before.Identities[owner] && !after.Identities[owner] {
			continue
		}
		if _, exists := after.Rules[key]; !exists && !after.unavailable(key, a, before) {
			add(a, Rule{})
		}
	}
	slices.SortFunc(out, func(a, b Change) int {
		return cmp.Or(cmp.Compare(cmp.Or(a.After.Line, a.Before.Line), cmp.Or(b.After.Line, b.Before.Line)), cmp.Compare(a.Title, b.Title), cmp.Compare(a.Before.Value, b.Before.Value), cmp.Compare(a.After.Value, b.After.Value))
	})
	return out
}

func (c *Change) declarationChange() {
	a, b := c.Before, c.After
	verb := "Changed"
	switch {
	case b.Line == 0:
		verb = "Removed"
	case a.Line == 0:
		verb = "Added"
	}
	c.Title = verb + " " + cmp.Or(b.Label, a.Label)
	c.High = b.Broad && !a.Broad
	switch c.Platform {
	case android:
		c.Detail = "Manifest merging and device grants can change which permissions the app receives."
	case privacy:
		c.Detail = "This is a usage description. The user still controls access."
	case entitlements:
		c.Detail = "Check the signed app’s entitlements and provisioning profile."
	case extension:
		c.Detail = "This is a manifest declaration. Optional permissions require a separate grant."
	}
}

func sorted(values []string) string {
	slices.Sort(values)
	return strings.Join(slices.Compact(values), ", ")
}
