// Command plugin is the Silo MusicBrainz metadata plugin.
package main

import (
	_ "embed"
	"log/slog"
	"os"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/provider"
)

// version is set at build time via -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

// userAgent identifies the plugin to MusicBrainz, which asks every client
// for a name, a version and a contact address.
func userAgent() string {
	v := version
	if v == "" {
		v = "dev"
	}
	return "SiloMusicBrainz/" + v + " ( https://github.com/neilmc78/silo-plugin-audio-musicbrainz )"
}

func main() {
	// go-plugin forwards the plugin's stderr to the host log.
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	mbProvider := provider.New(logger, userAgent())
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{MetadataProvider: mbProvider},
		runtime.WithConfigure(mbProvider.Configure),
	)
}
