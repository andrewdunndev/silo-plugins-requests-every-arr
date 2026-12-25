package flow

import (
	"context"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

// Settings is what an administrator chose.
type Settings struct {
	Manager Manager // nil until it is set up
	// OwnApproval leaves it to the manager to approve an order. Without it the
	// plugin approves there what was approved in Silo.
	OwnApproval bool
	Offer4K     bool
	Sender      Sender // nil: sending is off, and presses are only kept
}

// Configure replaces the settings. Calls in progress keep the old ones.
func (s *Server) Configure(settings Settings) { s.settings.Store(&settings) }

// Describe reports what can be asked for.
func (s *Server) Describe(context.Context, *pluginv1.DescribeRequestSystemRequest) (*pluginv1.DescribeRequestSystemResponse, error) {
	settings := s.settings.Load()
	out := &pluginv1.DescribeRequestSystemResponse{
		MediaTypes: []string{requestsystem.MediaMovie, requestsystem.MediaSeries}, Ready: settings.Manager != nil,
	}
	if !out.Ready {
		out.Problem = textNotSetUp
	}
	if settings.Offer4K {
		out.Permissions = []*pluginv1.RequestPermission{{
			Key: requestsystem.Permission4K, Name: name4K, Description: text4K,
			Suggested: pluginv1.RequestPermissionLevel_REQUEST_PERMISSION_LEVEL_APPROVAL,
		}}
	}
	return out, nil
}
