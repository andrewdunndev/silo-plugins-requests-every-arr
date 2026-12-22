package holyarrsrouter

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
)

// showSeasons is the test show, requested for the given seasons.
func showSeasons(seasons ...int32) *pluginv1.RequestDescriptor {
	return &pluginv1.RequestDescriptor{MediaType: "series", Title: "GoT", ExternalIds: show.ExternalIds, Seasons: seasons}
}

// showAsk is an ask for the test show, made by another HolyArrs user.
func showAsk(id int64, state string, seasons ...int) holyarrs.Ask {
	return holyarrs.Ask{ID: id, Kind: "show", TMDBID: "1399", Ref: "tmdb:1399", Quality: "standard", State: state, Seasons: seasons, People: []holyarrs.Asker{{ID: 9}}}
}

func TestFulfillSendsTheRequestedSeasons(t *testing.T) {
	f := newFake(t)
	resp := fulfill(t, showSeasons(2, 3), []*pluginv1.RequestedQuality{hd, uhd}, f.conn("c1", map[string]any{"supports_4k": true}))
	for _, tg := range resp.Targets {
		if tg.Status != "queued" || tg.ExternalStatus != "approved/searching" {
			t.Errorf("target = %+v", tg)
		}
	}
	if len(f.creates) != 2 {
		t.Fatalf("creates = %+v", f.creates)
	}
	for _, c := range f.creates {
		if !slices.Equal(c.Seasons, []int{2, 3}) {
			t.Errorf("create = %+v, want seasons 2 and 3", c)
		}
	}
}

// HolyArrs leaves out the seasons it already keeps up to date.
func TestFulfillTakesAnAskForFewerSeasons(t *testing.T) {
	f := newFake(t)
	answer := []int{2}
	f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
		reply(w, 201, map[string]any{"ask": showAsk(5, "approved", answer...)})
		return true
	}
	if tg := one(t, fulfill(t, showSeasons(1, 2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))); tg.ExternalId != "5" {
		t.Fatalf("target = %+v", tg)
	}
	answer = []int{3}
	if tg := one(t, fulfill(t, showSeasons(1, 2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))); tg.Status != "failed" || tg.ExternalId != "" {
		t.Fatalf("an ask for other seasons was taken: %+v", tg)
	}
}

// Silo approved only its own seasons: a waiting ask that also has someone
// else's is not approved, now or by a status check, nor once that person took
// their request back, which leaves their seasons on the ask.
func TestSeasonsOfSomeoneElseAreNotApproved(t *testing.T) {
	for name, theirs := range map[string][]int{"widened": {1}, "whole show": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.addAsk(showAsk(7, holyarrs.StateAsked, theirs...))
			tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if tg.Status != "queued" || tg.ExternalStatus != "asked" || !strings.Contains(tg.Message, "more than Silo's request") {
				t.Fatalf("target = %+v", tg)
			}
			for poll := range 4 {
				if poll == 1 {
					f.withdraw(7, 9)
				}
				st := checkStatusFor(t, showSeasons(2), []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: tg.ExternalId}}, f.conn("c1", nil))
				if len(st) != 1 || st[0].Status != "queued" || st[0].ExternalStatus != "asked" || !strings.Contains(st[0].Message, "more than Silo's request") {
					t.Fatalf("poll %d: statuses = %+v", poll, st)
				}
				if _, approves, _ := f.counts(); approves != 0 {
					t.Fatalf("poll %d: approves = %d, want 0", poll, approves)
				}
			}
		})
	}
}

// Asks are shared, so what Fulfill or a status check saw can be out of date by
// the time it approves: the ask is read again, and that read decides.
func TestAskIsReadAgainRightBeforeApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(a *holyarrs.Ask)
		status string // the external status reported, "" for the one seen first
		note   string
	}{
		"widened by someone else": {func(a *holyarrs.Ask) {
			a.Seasons, a.People = []int{2, 3}, append(a.People, holyarrs.Asker{ID: 9})
		}, "", "more than Silo's request"},
		"widened to the whole show": {func(a *holyarrs.Ask) {
			a.Seasons, a.People = nil, append(a.People, holyarrs.Asker{ID: 9})
		}, "", "more than Silo's request"},
		"turned down": {func(a *holyarrs.Ask) { a.State = holyarrs.StateTurnedDown }, "turned_down", ""},
		"approved":    {approveInPlace, "approved/searching", ""},
		"approved as another line": {func(a *holyarrs.Ask) {
			a.Quality = "own-x"
			approveInPlace(a)
		}, "approved/searching", ""},
		"other title":        {func(a *holyarrs.Ask) { a.TMDBID, a.Ref = "1", "tmdb:1" }, "", "changed while"},
		"other quality line": {func(a *holyarrs.Ask) { a.Quality = "own-x" }, "", "changed while"},
		"read fails":         {nil, "", "could not be checked again"},
	} {
		// The ask changes just before its nth read: the first is Fulfill's
		// check, or the second is a status check's.
		seed := func(f *fake, nth int) {
			reads := 0
			f.onGet = func(w http.ResponseWriter, id int64) bool {
				if reads++; reads != nth {
					return false
				}
				if tc.change == nil {
					reply(w, 503, nil)
					return true
				}
				tc.change(f.find(id))
				return false
			}
		}
		check := func(t *testing.T, f *fake, status, external, msg string) {
			t.Helper()
			want := tc.status
			if want == "" {
				want = "asked"
			}
			if external != want || !strings.Contains(msg, tc.note) || (status == "failed") != (want == "turned_down") {
				t.Errorf("status = %q %q %q", status, external, msg)
			}
			if _, approves, _ := f.counts(); approves != 0 {
				t.Errorf("approves = %d, want 0", approves)
			}
		}
		t.Run("fulfill "+name, func(t *testing.T) {
			f := newFake(t)
			seed(f, 1)
			tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			check(t, f, tg.Status, tg.ExternalStatus, tg.Message)
		})
		t.Run("status check "+name, func(t *testing.T) {
			f := newFake(t)
			a := showAsk(7, holyarrs.StateAsked, 2)
			a.Mine, a.People = true, []holyarrs.Asker{{ID: 3}}
			f.addAsk(a)
			seed(f, 2)
			st := checkStatusFor(t, showSeasons(2), []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "7~a0.0.h.standard"}}, f.conn("c1", nil))
			if len(st) != 1 {
				t.Fatalf("statuses = %+v", st)
			}
			check(t, f, st[0].Status, st[0].ExternalStatus, st[0].Message)
		})
	}
}

// One Silo request says nothing about another, so an ask widened by the next
// request is left to HolyArrs, by a status check for either.
func TestSeasonsOfTwoSiloRequestsAreNotApproved(t *testing.T) {
	f := newFake(t)
	f.onApprove = func(w http.ResponseWriter, _ int64) bool {
		reply(w, 503, map[string]string{"error": "slow"})
		return true
	}
	first := one(t, fulfill(t, showSeasons(1), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	f.onApprove = nil
	second := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if first.ExternalStatus != "asked" || second.ExternalStatus != "asked" || len(f.asks) != 1 || !slices.Equal(f.asks[0].Seasons, []int{1, 2}) {
		t.Fatalf("first=%+v second=%+v asks=%+v", first, second, f.asks)
	}
	for season, tg := range map[int32]*pluginv1.FulfillmentTarget{1: first, 2: second} {
		st := checkStatusFor(t, showSeasons(season), []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: tg.ExternalId}}, f.conn("c1", nil))
		if len(st) != 1 || st[0].ExternalStatus != "asked" || !strings.Contains(st[0].Message, "more than Silo's request") {
			t.Errorf("season %d: statuses = %+v", season, st)
		}
	}
	if _, approves, _ := f.counts(); approves != 1 {
		t.Fatalf("approves = %d, want only the first request's failed one", approves)
	}
}

// Only what an ask holds decides whether it is approved, not who is on it: an
// ask only this account is on is approved, at request time and by a status
// check, when it asks for nothing beyond the request.
func TestApprovalFollowsWhatTheAskHolds(t *testing.T) {
	episode := showAsk(7, holyarrs.StateAsked, 2)
	episode.Episodes = []holyarrs.AskEpisodes{{Season: 3}}
	future := showAsk(7, holyarrs.StateAsked, 2)
	future.FutureOnly = true
	for name, tc := range map[string]struct {
		ask       holyarrs.Ask
		requested []int32
		approved  bool
	}{
		"same season":                {showAsk(7, holyarrs.StateAsked, 2), []int32{2}, true},
		"fewer seasons":              {showAsk(7, holyarrs.StateAsked, 2), []int32{2, 3}, true},
		"season of the whole show":   {showAsk(7, holyarrs.StateAsked, 2), nil, true},
		"whole show":                 {showAsk(7, holyarrs.StateAsked), nil, true},
		"specials with whole show":   {showAsk(7, holyarrs.StateAsked, 0, 2), nil, false},
		"another season":             {showAsk(7, holyarrs.StateAsked, 2, 3), []int32{2}, false},
		"whole show for a season":    {showAsk(7, holyarrs.StateAsked), []int32{2}, false},
		"episode of another season":  {episode, []int32{2}, false},
		"future seasons beside ours": {future, []int32{2}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.ask.Mine, tc.ask.People = true, []holyarrs.Asker{{ID: 3}}
			f.addAsk(tc.ask)
			f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
				reply(w, 200, map[string]any{"ask": tc.ask, "already": true})
				return true
			}
			// The first approval fails, so the status check has one to send.
			f.onApprove = func(w http.ResponseWriter, _ int64) bool {
				if len(f.approves) > 1 {
					return false
				}
				reply(w, 503, nil)
				return true
			}
			tg := one(t, fulfill(t, showSeasons(tc.requested...), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			_, atRequest, _ := f.counts()
			st := checkStatusFor(t, showSeasons(tc.requested...), []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: tg.ExternalId}}, f.conn("c1", nil))
			_, approves, _ := f.counts()
			want, external := 0, "asked"
			if tc.approved {
				want, external = 1, "approved/searching"
			}
			if tg.ExternalStatus != "asked" || atRequest != want || approves != 2*want || len(st) != 1 || st[0].ExternalStatus != external {
				t.Fatalf("target = %+v, statuses = %+v, approves = %d then %d", tg, st, atRequest, approves)
			}
		})
	}
}

// A 409 that is not ready says the requested seasons are not in yet, whatever
// an older ask that is done says.
func TestFulfillSeasonsInLibrary(t *testing.T) {
	f := newFake(t)
	f.addAsk(showAsk(3, holyarrs.StateAvailable))
	f.addAsk(showAsk(4, holyarrs.StateApproved, 1))
	f.inLibrary["tmdb:1399"] = map[string]any{"error": "x", "title_id": 9, "ready": false}
	tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalId != "" || tg.ExternalStatus != "in_library" {
		t.Fatalf("not ready: target = %+v", tg)
	}
	f.inLibrary["tmdb:1399"]["ready"] = true
	tg = one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "completed" || tg.ExternalId != "" {
		t.Fatalf("ready: target = %+v", tg)
	}
}

// HolyArrs leaves out seasons it keeps already, so the ask behind a lost
// answer can name fewer than were requested.
func TestFulfillLostAnswerForFewerSeasons(t *testing.T) {
	for name, requested := range map[string][]int32{"whole show": nil, "named seasons": {1, 2}} {
		for _, state := range []string{holyarrs.StateAsked, holyarrs.StateApproved} {
			t.Run(name+" "+state, func(t *testing.T) {
				f := newFake(t)
				f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
					if len(f.creates) == 1 {
						a := showAsk(5, state, 2)
						a.Mine, a.People = true, []holyarrs.Asker{{ID: 3}}
						if state == holyarrs.StateApproved {
							approveInPlace(&a)
						}
						f.asks = append(f.asks, &a)
						reply(w, 503, nil)
						return true
					}
					if state == holyarrs.StateApproved {
						reply(w, 409, map[string]any{"error": "x", "title_id": 9, "ready": false})
						return true
					}
					return false // joined and widened
				}
				tg := one(t, fulfill(t, showSeasons(requested...), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
				if !strings.HasPrefix(tg.ExternalId, "5") || tg.Status != "queued" || len(f.asks) != 1 || len(f.creates) != 2 {
					t.Fatalf("target = %+v, asks = %d, creates = %d", tg, len(f.asks), len(f.creates))
				}
			})
		}
	}
}

// An older ask for some of the seasons is not the lost one: the rest is asked
// for, and that ask is the one tracked.
func TestFulfillLostAnswerBesideAnOlderAsk(t *testing.T) {
	f := newFake(t)
	old := showAsk(5, holyarrs.StateApproved, 1)
	old.Mine = true
	f.addAsk(old)
	f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
		if len(f.creates) > 1 {
			return false
		}
		reply(w, 503, nil)
		return true
	}
	tg := one(t, fulfill(t, showSeasons(1, 2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || strings.HasPrefix(tg.ExternalId, "5") || len(f.asks) != 2 {
		t.Fatalf("target = %+v, asks = %d", tg, len(f.asks))
	}
}

func TestSameAsk(t *testing.T) {
	ask := showAsk(7, holyarrs.StateAsked, 2)
	widened := showAsk(7, holyarrs.StateAsked, 2, 3)
	if !sameAsk(&ask, &widened) {
		t.Error("a widened ask is still the same ask")
	}
	for name, change := range map[string]func(a *holyarrs.Ask){
		"id":      func(a *holyarrs.Ask) { a.ID = 8 },
		"kind":    func(a *holyarrs.Ask) { a.Kind = "movie" },
		"tmdb id": func(a *holyarrs.Ask) { a.TMDBID = "1" },
		"ref":     func(a *holyarrs.Ask) { a.Ref = "tmdb:1" },
		"4k":      func(a *holyarrs.Ask) { a.FourK = true },
		"quality": func(a *holyarrs.Ask) { a.Quality = "own-x" },
	} {
		other := ask
		change(&other)
		if sameAsk(&ask, &other) {
			t.Errorf("an ask with another %s was taken for the same", name)
		}
	}
}

// Someone deciding the ask first is reported with the choices that were not
// used, whether the plugin sees it before its approval or as a 409 to it.
func TestDecidedByAnotherBeforeOurApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		decide func(a *holyarrs.Ask)
		noted  bool
	}{
		"approved":    {approveInPlace, true},
		"turned down": {func(a *holyarrs.Ask) { a.State = holyarrs.StateTurnedDown }, false},
	} {
		for _, late := range []bool{false, true} {
			f := newFake(t)
			if late {
				f.onApprove = func(_ http.ResponseWriter, id int64) bool { tc.decide(f.find(id)); return false }
			} else {
				f.onGet = func(_ http.ResponseWriter, id int64) bool { tc.decide(f.find(id)); return false }
			}
			tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"show_pick_rules": "8"})))
			if strings.Contains(tg.Message, "Pick rules 8 not applied") != tc.noted || tg.ExternalStatus == "asked" {
				t.Errorf("%s, late %v: target = %+v", name, late, tg)
			}
		}
	}
}

// When the second answer says every requested season is in, the older ask is
// not what is left to track: the target is done, as on a first 409.
func TestFulfillLostAnswerThenReady(t *testing.T) {
	for name, lost := range map[string]func(w http.ResponseWriter){
		"no answer": func(w http.ResponseWriter) { reply(w, 503, nil) },
		"no ask id": func(w http.ResponseWriter) { reply(w, 201, map[string]any{}) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			old := showAsk(5, holyarrs.StateApproved, 1)
			old.Mine = true
			f.addAsk(old)
			f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
				if len(f.creates) == 1 {
					lost(w)
				} else {
					reply(w, 409, map[string]any{"error": "x", "title_id": 9, "ready": true})
				}
				return true
			}
			tg := one(t, fulfill(t, showSeasons(1, 2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if tg.Status != "completed" || tg.ExternalId != "" || tg.ExternalStatus != holyarrs.StateAvailable || len(f.creates) != 2 {
				t.Fatalf("target = %+v, creates = %d", tg, len(f.creates))
			}
		})
	}
}

// An ask for single episodes or for future seasons only gives neither a
// season nor the whole show: it is not taken from HolyArrs' answer, nor as
// the ask behind a lost one.
func TestFulfillRefusesEpisodeAndFutureOnlyAsks(t *testing.T) {
	episode := showAsk(5, holyarrs.StateAsked)
	episode.Episodes = []holyarrs.AskEpisodes{{Season: 2}}
	mixed := showAsk(5, holyarrs.StateAsked, 1)
	mixed.Episodes = []holyarrs.AskEpisodes{{Season: 2}}
	future := showAsk(5, holyarrs.StateAsked)
	future.FutureOnly = true
	for name, tc := range map[string]struct {
		ask       holyarrs.Ask
		requested []int32
	}{
		"episode for a season":              {episode, []int32{2}},
		"episode for the whole show":        {episode, nil},
		"season and episode for two":        {mixed, []int32{1, 2}},
		"season and episode for whole show": {mixed, nil},
		"future only for a season":          {future, []int32{2}},
		"future only for the whole show":    {future, nil},
	} {
		tc.ask.Mine = true
		t.Run("answer "+name, func(t *testing.T) {
			f := newFake(t)
			f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
				reply(w, 201, map[string]any{"ask": tc.ask})
				return true
			}
			tg := one(t, fulfill(t, showSeasons(tc.requested...), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if _, approves, _ := f.counts(); tg.Status != "failed" || tg.ExternalId != "" || approves != 0 || !strings.Contains(tg.Message, "does not cover the requested seasons") {
				t.Fatalf("target = %+v, approves = %d", tg, approves)
			}
		})
		t.Run("lost "+name, func(t *testing.T) {
			f := newFake(t)
			f.addAsk(tc.ask)
			f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
				reply(w, 503, nil)
				return true
			}
			tg := one(t, fulfill(t, showSeasons(tc.requested...), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if creates, approves, _ := f.counts(); tg.Status != "failed" || tg.ExternalId != "" || creates != 1 || approves != 0 {
				t.Fatalf("target = %+v, creates = %d, approves = %d", tg, creates, approves)
			}
		})
	}
}

// The second answer after a lost one is checked like the first.
func TestFulfillLostAnswerThenAnEpisodeAsk(t *testing.T) {
	f := newFake(t)
	old := showAsk(5, holyarrs.StateApproved, 1)
	old.Mine = true
	f.addAsk(old)
	f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
		if len(f.creates) == 1 {
			reply(w, 503, nil)
			return true
		}
		a := showAsk(6, holyarrs.StateAsked)
		a.Episodes = []holyarrs.AskEpisodes{{Season: 2}}
		reply(w, 200, map[string]any{"ask": a, "joined": true})
		return true
	}
	tg := one(t, fulfill(t, showSeasons(1, 2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if _, approves, _ := f.counts(); tg.Status != "failed" || tg.ExternalId != "" || approves != 0 {
		t.Fatalf("target = %+v, approves = %d", tg, approves)
	}
}

// A decision read from another ask says nothing about this one.
func TestDecisionOnAnotherAskIsIgnored(t *testing.T) {
	f := newFake(t)
	f.onGet = func(w http.ResponseWriter, _ int64) bool {
		reply(w, 200, showAsk(8, holyarrs.StateTurnedDown, 2))
		return true
	}
	tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if _, approves, _ := f.counts(); tg.Status != "queued" || !strings.Contains(tg.Message, "changed while") || approves != 0 {
		t.Fatalf("target = %+v, approves = %d", tg, approves)
	}
}

func TestFulfillUnknownSeason(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
		reply(w, 400, map[string]string{"error": "the show has no such season"})
		return true
	}
	tg := one(t, fulfill(t, showSeasons(99), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "failed" || !strings.Contains(tg.Message, "may not list one of the requested seasons") || strings.Contains(tg.Message, "no such season") {
		t.Fatalf("target = %+v", tg)
	}
}
