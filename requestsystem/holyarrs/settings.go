package holyarrs

import (
	"net/url"
	"strings"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

// The settings entry of the manifest and its fields.
const (
	entryKey      = "holyarrs"
	fieldURL      = "url"
	fieldKey      = "api_key"
	fieldApproval = "approval"
	fieldOffer4K  = "offer_4k"

	approvalHolyArrs = "holyarrs"
)

type settings struct {
	empty       bool
	address     string // "" if there is none that works
	key         string
	ownApproval bool
	offer4K     bool
}

func read(entries []*pluginv1.ConfigEntry) settings {
	out := settings{empty: true}
	for _, entry := range entries {
		if entry.GetKey() != entryKey {
			continue
		}
		fields := entry.GetValue().GetFields()
		out = settings{
			empty:       len(fields) == 0,
			address:     addressOf(fields[fieldURL].GetStringValue()),
			key:         strings.TrimSpace(fields[fieldKey].GetStringValue()),
			ownApproval: fields[fieldApproval].GetStringValue() == approvalHolyArrs,
			offer4K:     fields[fieldOffer4K].GetBoolValue(),
		}
	}
	return out
}

// Settings makes the settings of the request system. Without an address and a
// key it has no manager, and says that it is not set up.
func Settings(entries []*pluginv1.ConfigEntry) flow.Settings {
	s := read(entries)
	out := flow.Settings{OwnApproval: s.ownApproval, Offer4K: s.offer4K}
	if s.address != "" && s.key != "" {
		out.Manager = newManager(s.address, s.key)
		out.Sender = newSender(s.address, s.key)
	}
	return out
}

// addressOf writes an address in one way, since it also tells servers apart.
// It returns "" for one that can't be used, or that has a credential in it.
func addressOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	host := strings.ToLower(u.Host)
	switch u.Scheme { // lower case already
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	default:
		return ""
	}
	return u.Scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
}
