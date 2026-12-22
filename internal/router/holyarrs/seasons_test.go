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
// else's is not approved, now or by a status check.
func TestSeasonsOfSomeoneElseAreNotApproved(t *testing.T) {
	for name, theirs := range map[string][]int{"widened": {1}, "whole show": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.addAsk(showAsk(7, holyarrs.StateAsked, theirs...))
			tg := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if tg.Status != "queued" || tg.ExternalStatus != "asked" || !strings.Contains(tg.Message, "seasons Silo did not approve") {
				t.Fatalf("target = %+v", tg)
			}
			st := checkStatusFor(t, showSeasons(2), []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: tg.ExternalId}}, f.conn("c1", nil))
			if len(st) != 1 || st[0].Status != "queued" || st[0].ExternalStatus != "asked" {
				t.Fatalf("statuses = %+v", st)
			}
			if _, approves, _ := f.counts(); approves != 0 {
				t.Fatalf("approves = %d, want 0", approves)
			}
		})
	}
}

// Seasons only this account asked for came from Silo requests, so an ask
// widened by the next request is approved whole.
func TestSeasonsOfTwoSiloRequestsAreApproved(t *testing.T) {
	f := newFake(t)
	f.onApprove = func(w http.ResponseWriter, _ int64) bool {
		reply(w, 503, map[string]string{"error": "slow"})
		return true
	}
	first := one(t, fulfill(t, showSeasons(1), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	f.onApprove = nil
	second := one(t, fulfill(t, showSeasons(2), []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if first.ExternalStatus != "asked" || second.ExternalStatus != "approved/searching" || len(f.asks) != 1 || !slices.Equal(f.asks[0].Seasons, []int{1, 2}) {
		t.Fatalf("first=%+v second=%+v asks=%+v", first, second, f.asks)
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
