package holyarrs

import (
	"context"
	"slices"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	api "github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

const (
	// checkWithin is less than the 20 seconds the host waits.
	checkWithin = 15 * time.Second

	// permAutoApproveShows is not in every-arr's client. HolyArrs approves
	// shows by it alone, and movies by auto_approve.
	permAutoApproveShows = "auto_approve_shows"

	noAddress   = "Enter the address of HolyArrs, such as http://holyarrs:6262, without a user name or a query."
	noKey       = "Enter an API key of HolyArrs."
	unreachable = "HolyArrs did not answer at this address."
	redirects   = "This address leads to another one. Enter the address that HolyArrs itself has."
	busy        = "HolyArrs can't answer at the moment. Try again later."
	badKey      = "HolyArrs did not accept this API key."
	forbidden   = "HolyArrs does not let the account of this API key read what the check needs."
	lacking     = "The account of this API key lacks these permissions in HolyArrs: "
	noStandard  = "The account of this API key can't ask for the standard quality of both movies and shows in HolyArrs."
	no4K        = "The account of this API key can't ask for 4K for both movies and shows in HolyArrs."

	// Whoever decides about requests, HolyArrs must not approve by itself. It
	// approves all that waits for a show at once, so also seasons that nobody
	// approved.
	useMember     = " Use a member account that is only for Silo and has no auto-approve permission."
	unknownRights = "HolyArrs does not say which rights the account of this API key has, so its requests might be approved without anyone looking." + useMember
	ownerKey      = "This API key belongs to the owner of HolyArrs, whose requests may be approved without anyone looking." + useMember
	autoApproves  = "HolyArrs approves the requests of this account by itself, without anyone looking." + useMember
)

// Checks is Check Connection on the settings page.
type Checks struct {
	pluginv1.UnimplementedConfigurationChecksServer
}

// TestConfiguration tests settings that are not saved.
func (Checks) TestConfiguration(ctx context.Context, req *pluginv1.TestConfigurationRequest) (*pluginv1.TestConfigurationResponse, error) {
	s := read(req.GetConfig())
	if s.empty && req.GetBeforeSave() { // this takes the settings away
		return &pluginv1.TestConfigurationResponse{Ok: true}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkWithin)
	defer cancel()
	field, message := s.check(ctx)
	out := &pluginv1.TestConfigurationResponse{Ok: message == "", Message: message}
	if field != "" {
		out.FieldErrors = map[string]string{field: message}
	}
	return out, nil
}

// check returns what is wrong, and the field it is about if there is one.
func (s settings) check(ctx context.Context) (field, message string) {
	switch {
	case s.address == "":
		return fieldURL, noAddress
	case s.key == "":
		return fieldKey, noKey
	}
	// Orders do not survive a redirect, though reads do.
	if err := direct(s.address, s.key).GetJSON(ctx, "/api/v1/auth/me", nil); api.StatusCode(err)/100 == 3 {
		return fieldURL, redirects
	}
	client := api.New(s.address, s.key)
	me, err := client.GetMe(ctx)
	if err != nil {
		return explain(err)
	}
	needed := []string{api.PermAsk}
	if !s.ownApproval {
		needed = append(needed, api.PermApprove)
	}
	if s.offer4K {
		needed = append(needed, api.PermAskFourK)
	}
	switch {
	case me.Role == "owner":
		return fieldKey, ownerKey
	case me.Role != "admin" && me.Role != "member", me.Perms == nil:
		return fieldKey, unknownRights
	case me.Has(api.PermAutoApprove), me.Has(permAutoApproveShows):
		return fieldKey, autoApproves
	}
	if missing := slices.DeleteFunc(needed, me.Has); len(missing) > 0 {
		return "", lacking + strings.Join(missing, ", ") + "."
	}
	limit, err := client.GetLimit(ctx)
	if err != nil {
		return explain(err)
	}
	for _, kind := range []string{api.KindMovie, api.KindShow} {
		if _, ok := limit.Line(kind, api.QualityStandard); !ok {
			return "", noStandard
		}
		if _, ok := limit.Line(kind, api.QualityFourK); s.offer4K && !ok {
			return fieldOffer4K, no4K
		}
	}
	return "", ""
}

func explain(err error) (field, message string) {
	switch sorted(err, false).Kind {
	case flow.BadKey:
		return fieldKey, badKey
	case flow.Forbidden:
		return "", forbidden
	case flow.Busy:
		return "", busy
	}
	return fieldURL, unreachable
}
