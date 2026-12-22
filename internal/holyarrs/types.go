// Package holyarrs is a small client for the HolyArrs request ("ask") API.
// It knows HolyArrs' wire shapes and status vocabulary and nothing about
// Silo; the router package maps between the two.
//
// Wire shapes follow the HolyArrs source (app/backend/internal/requests),
// which is the source of truth where the OpenAPI document is incomplete.
package holyarrs

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Ask kinds, as HolyArrs names them.
const (
	KindMovie = "movie"
	KindShow  = "show"
)

// Ask states (app/backend/internal/core/model AskAsked and friends).
const (
	StateAsked      = "asked"       // waiting for approval
	StateApproved   = "approved"    // HolyArrs is getting it
	StateTurnedDown = "turned_down" // declined (by a person or the streaming-services rule)
	StateAvailable  = "available"   // everything asked for is in the library
)

// Step kinds of an approved ask (requests.Step.Kind).
const (
	StepSearching      = "searching"
	StepDownloading    = "downloading"
	StepImporting      = "importing"
	StepWaitingOnAdmin = "waiting_on_admin"
	StepWaiting        = "waiting" // searched, nothing suitable found yet
	StepNotOut         = "not_out" // not released yet
	StepNotKept        = "not_kept"
)

// Built-in quality lines (requests.QualityStandard, requests.QualityFourK).
// Owner-added lines have ids starting with OwnQualityPrefix.
const (
	QualityStandard  = "standard"
	QualityFourK     = "4k"
	OwnQualityPrefix = "own-"
)

// AskBody is the POST /api/v1/asks body for a movie or a show. Quality picks
// a line by id; "4k" is the same as four_k: true. Single episodes are never
// sent.
type AskBody struct {
	ID      string `json:"id"`   // "tmdb:693134"; shows also take tvdb:, imdb:
	Kind    string `json:"kind"` // movie | show
	Quality string `json:"quality,omitempty"`
	// Seasons are the seasons of a show to ask for, as TMDB numbers them
	// (0: specials). Empty asks for the whole show.
	Seasons []int `json:"seasons,omitempty"`
	// Follow is always false: the ask must not land on the integration
	// account's calendar.
	Follow bool `json:"follow"`
}

// Step says where an approved ask is (requests.Step).
type Step struct {
	Kind string `json:"kind"`
	// Text is the search's own words for why it waits. It can name
	// releases or indexers, so the plugin never forwards it.
	Text string `json:"text,omitempty"`
}

// Ask is the subset of HolyArrs' ask view (requests.View) the plugin reads.
type Ask struct {
	ID           int64      `json:"id"`
	Kind         string     `json:"kind"`
	TMDBID       string     `json:"tmdb_id"`
	Ref          string     `json:"ref"` // the id it was added by, e.g. tmdb:1399
	Seasons      []int      `json:"seasons"`
	FourK        bool       `json:"four_k"`
	Quality      string     `json:"quality"`
	State        string     `json:"state"`
	StateLabel   string     `json:"state_label"`
	TitleID      *int64     `json:"title_id"`
	AutoApproved bool       `json:"auto_approved"`
	AvailableAt  *time.Time `json:"available_at"`
	Step         *Step      `json:"step"`
	// Problem says why an approved ask will not reach the library.
	Problem string `json:"problem"`
	// Adding: approved moments ago, title still being added.
	Adding bool `json:"adding"`
	Mine   bool `json:"mine"`
	// Episodes are single episodes asked for, of seasons not asked for whole.
	Episodes []AskEpisodes `json:"episodes"`
	// FutureOnly: only what airs from when it was asked for.
	FutureOnly bool `json:"future_only"`
	// People are everyone who asked and did not withdraw. What those who did
	// asked for stays on the ask, so approval never depends on this.
	People []Asker `json:"people"`
}

// AskEpisodes names a season an ask wants single episodes of.
type AskEpisodes struct {
	Season int `json:"season"`
}

// Asker is one of the people on an ask.
type Asker struct {
	ID int64 `json:"id"`
}

// Covers reports whether the ask asks for all of seasons (empty: the whole
// show). A movie ask covers the empty list.
func (a Ask) Covers(seasons []int) bool {
	if len(a.Seasons) == 0 && len(a.Episodes) == 0 && !a.FutureOnly {
		return true
	}
	return len(seasons) > 0 && !slices.ContainsFunc(seasons, func(n int) bool { return !slices.Contains(a.Seasons, n) })
}

// Beyond reports whether the ask asks for anything outside seasons (empty:
// the whole show, which in HolyArrs leaves out the specials, season 0).
func (a Ask) Beyond(seasons []int) bool {
	if len(seasons) == 0 {
		return slices.Contains(a.Seasons, 0) ||
			slices.ContainsFunc(a.Episodes, func(e AskEpisodes) bool { return e.Season == 0 })
	}
	return a.Covers(nil) || a.FutureOnly ||
		slices.ContainsFunc(a.Seasons, func(n int) bool { return !slices.Contains(seasons, n) }) ||
		slices.ContainsFunc(a.Episodes, func(e AskEpisodes) bool { return !slices.Contains(seasons, e.Season) })
}

// Narrows reports whether the ask is for some whole seasons out of seasons
// (empty: the whole show) and nothing else, which is what HolyArrs makes of a
// request when it keeps the rest up to date already. An ask for single
// episodes or for future seasons only never is. One that has specials beside
// seasons of the whole show counts too: it is wider only by those.
func (a Ask) Narrows(seasons []int) bool {
	return len(a.Seasons) > 0 && len(a.Episodes) == 0 && !a.FutureOnly && (len(seasons) == 0 || !a.Beyond(seasons))
}

// AskResult is the envelope of POST /asks and POST /asks/{id}/approve.
type AskResult struct {
	Ask Ask `json:"ask"`
	// Joined: someone had asked already and the account was added to it.
	Joined bool `json:"joined"`
	// Already: the account had asked already (a retry).
	Already bool `json:"already"`
	// Notice is the approve route's remark when the picked quality was not
	// used or the title was skipped for a streaming service.
	Notice string `json:"notice"`
}

// askPage is the GET /api/v1/asks envelope.
type askPage struct {
	Asks  []Ask `json:"asks"`
	Total int   `json:"total"`
}

// Me is the subset of GET /api/v1/auth/me the plugin reads.
type Me struct {
	ID    int64    `json:"id"`
	Name  string   `json:"name"`
	Via   string   `json:"via"` // api_key for a key
	Role  string   `json:"role"`
	Perms []string `json:"perms"` // effective permissions
}

// HolyArrs permissions the plugin cares about (webserver.Perm values).
const (
	PermAsk              = "ask"
	PermAskFourK         = "ask_four_k"
	PermApprove          = "approve"
	PermAutoApprove      = "auto_approve"
	PermAutoApproveFourK = "auto_approve_four_k"
)

// Has reports whether the account holds perm.
func (m *Me) Has(perm string) bool {
	for _, p := range m.Perms {
		if p == perm {
			return true
		}
	}
	return false
}

// QualityChoice is one quality line an account may ask for
// (requests.QualityChoice). Name is empty for a built-in line the owner did
// not rename. Extra lines are kept as their own copy, as the 4K line is.
type QualityChoice struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Extra bool   `json:"extra"`
}

// Label is the line's name as people see it.
func (q QualityChoice) Label() string {
	if q.Name != "" {
		return q.Name
	}
	switch q.ID {
	case QualityStandard:
		return "Standard"
	case QualityFourK:
		return "4K"
	}
	return q.ID
}

// Limit is the subset of GET /api/v1/asks/limit the plugin reads: the
// quality lines the account may pick, per kind.
type Limit struct {
	Qualities struct {
		Movie []QualityChoice `json:"movie"`
		Show  []QualityChoice `json:"show"`
	} `json:"qualities"`
}

// Lines returns the account's quality lines for an ask kind.
func (l *Limit) Lines(kind string) []QualityChoice {
	if kind == KindShow {
		return l.Qualities.Show
	}
	return l.Qualities.Movie
}

// Line finds a quality line of kind by id.
func (l *Limit) Line(kind, id string) (QualityChoice, bool) {
	for _, q := range l.Lines(kind) {
		if q.ID == id {
			return q, true
		}
	}
	return QualityChoice{}, false
}

// PickRules is one set of HolyArrs Pick rules (downloads.PickRulesView): the
// quality profile that decides which releases are grabbed. Kinds lists movie,
// show or music; older presets may list none.
type PickRules struct {
	ID     int64    `json:"id"`
	Name   string   `json:"name"`
	Kinds  []string `json:"kinds"`
	Preset bool     `json:"preset"`
}

// Fits reports whether the rules can be used for an ask kind: never music
// rules for a movie or show, and rules that name kinds must name this one.
func (p PickRules) Fits(kind string) bool {
	if len(p.Kinds) == 0 {
		return true
	}
	for _, k := range p.Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// pickRulesPage is the GET /api/v1/pick-rules envelope.
type pickRulesPage struct {
	PickRules []PickRules `json:"pick_rules"`
}

// ApproveBody is the POST /api/v1/asks/{id}/approve body. Zero fields are left
// out, so HolyArrs applies its request settings.
type ApproveBody struct {
	PickRulesID     int64 `json:"pick_rules_id,omitempty"`
	LibraryFolderID int64 `json:"library_folder_id,omitempty"`
}

// Empty reports whether the body leaves everything to HolyArrs' settings.
func (b ApproveBody) Empty() bool { return b.PickRulesID == 0 && b.LibraryFolderID == 0 }

// LibraryFolder is a HolyArrs Library folder (GET /api/v1/library-folders).
type LibraryFolder struct {
	ID        int64  `json:"id"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	FreeSpace int64  `json:"free_space"`
	Health    string `json:"health"`
	LookOnly  bool   `json:"look_only"`
	// StorageGroup names the turned-on storage group the folder is in
	// (HolyArrs with storage groups); "" for none.
	StorageGroup string `json:"storage_group"`
}

// OptionLabel names the folder for a select: its label or path, the storage
// group it belongs to, and its free space.
func (f LibraryFolder) OptionLabel() string {
	name := f.Path
	if f.Label != "" {
		name = f.Label + " (" + f.Path + ")"
	}
	var extra []string
	if f.StorageGroup != "" {
		extra = append(extra, "group "+f.StorageGroup)
	}
	if f.FreeSpace > 0 {
		extra = append(extra, humanBytes(f.FreeSpace)+" free")
	}
	if len(extra) > 0 {
		name += " — " + strings.Join(extra, ", ")
	}
	return name
}

// humanBytes formats a byte count in binary units with one decimal.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

type libraryFoldersPage struct {
	LibraryFolders []LibraryFolder `json:"library_folders"`
}

// PermManageLibrary is needed to list Pick rules.
const PermManageLibrary = "manage_library"
