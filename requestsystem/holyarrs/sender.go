package holyarrs

import (
	"context"
	"strconv"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httpclient"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

// Only a lab build sets this, with -ldflags -X. HolyArrs has no route for the
// signal, so a normal build has no path and can't send.
var signalPath string

type sender struct {
	raw  *httpclient.Client // follows no redirect, as an order doesn't
	path string
}

// newSender returns nil, which turns sending off, unless the build has a path.
func newSender(address, key string) flow.Sender {
	if signalPath == "" {
		return nil
	}
	return &sender{raw: direct(address, key), path: signalPath}
}

type signalBody struct {
	Event      string      `json:"event"`
	SignalID   string      `json:"signal_id"`
	Title      signalTitle `json:"title"`
	WholeTitle bool        `json:"whole_title"`
	Seasons    []int32     `json:"seasons"`
	Requesters int         `json:"requesters"`
	Asks       []int64     `json:"holyarrs_requests"`
}

type signalTitle struct {
	MediaType   string            `json:"media_type"`
	ExternalIDs map[string]string `json:"external_ids"`
	Name        string            `json:"name"`
	Year        int32             `json:"year"`
}

func (s *sender) Send(ctx context.Context, signal flow.Signal) error {
	title := signal.Title
	body := signalBody{
		Event: "requesters_done", SignalID: signal.ID, WholeTitle: signal.Whole, Requesters: signal.Requesters,
		Title:   signalTitle{title.GetMediaType(), title.GetExternalIds(), title.GetName(), title.GetYear()},
		Seasons: append([]int32{}, signal.Seasons...), Asks: []int64{}, // empty lists, not null
	}
	for _, id := range signal.Orders {
		if number, err := strconv.ParseInt(id, 10, 64); err == nil {
			body.Asks = append(body.Asks, number)
		}
	}
	if err := s.raw.PostJSON(ctx, s.path, body, nil); err != nil {
		return sorted(err, true) // without the address or an answer
	}
	return nil
}
