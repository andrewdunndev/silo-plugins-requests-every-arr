// Command requestsystem is a request system for Silo that orders from
// HolyArrs.
package main

import (
	"context"
	_ "embed"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/holyarrs"
)

var version string // set when a release is built

//go:embed manifest.json
var manifestJSON []byte

func main() {
	server := flow.New(func() flow.Host { return runtime.Host().RequestSystem() }, time.Now)
	runtime.ServeManifestWithOptions(manifestJSON, version, runtime.CapabilityServers{},
		runtime.WithRequestSystem(server),
		runtime.WithConfigurationChecks(holyarrs.Checks{}),
		runtime.WithConfigure(func(_ context.Context, entries []*pluginv1.ConfigEntry) error {
			server.Configure(holyarrs.Settings(entries))
			return nil
		}))
}
