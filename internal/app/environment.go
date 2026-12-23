package app

import (
	"log/slog"

	"github.com/stelfin/stelfin/internal/config"
)

// warnUnknownVariables logs one warning for each STELFIN_ variable the
// configuration does not read, with the nearest known name when one is close
// enough to be the intended spelling. It never stops startup: an unknown name
// is most often a typo, but it could also be a variable a newer release reads.
func warnUnknownVariables(log *slog.Logger, environ []string) {
	for _, name := range config.UnknownVariables(environ) {
		if known, ok := config.ClosestVariable(name); ok {
			log.Warn("unrecognised environment variable is ignored; did you mean "+known+"?",
				"variable", name, "suggestion", known)
			continue
		}
		log.Warn("unrecognised environment variable is ignored", "variable", name)
	}
}
