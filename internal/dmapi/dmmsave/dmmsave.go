package dmmsave

import (
	"fmt"

	"sdmm/internal/dmapi/dmenv"

	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/util"

	"github.com/rs/zerolog/log"
)

func Save(dme *dmenv.Dme, dmm *dmmap.Dmm, cfg Config) {
	SaveV(dme, dmm, dmm.Path.Absolute, cfg)
}

// SaveV saves the map to the provided path and shows an error dialog to the user if the save failed.
func SaveV(dme *dmenv.Dme, dmm *dmmap.Dmm, path string, cfg Config) {
	if err := SaveE(dme, dmm, path, cfg); err != nil {
		util.ShowErrorDialog(err.Error())
	}
}

// SaveE saves the map to the provided path and returns an error if the save failed.
// Unlike SaveV it never interacts with the user, so it's safe to use in a headless mode.
func SaveE(dme *dmenv.Dme, dmm *dmmap.Dmm, path string, cfg Config) error {
	log.Printf("save started [%s]...", path)

	sp, err := makeSaveProcess(cfg, dme, dmm, path)
	if err != nil {
		log.Print("unable to start save process")
		return fmt.Errorf("unable to start save process: %w", err)
	}

	if cfg.SanitizeVariables {
		sp.sanitizeVariables()
	}

	sp.handleReusedKeys()
	if err = sp.handleLocationsWithoutKeys(); err != nil {
		log.Print("unable to handle locations without keys:", err)
		return fmt.Errorf("unable to save the map: %w", err)
	}
	if err = sp.output.Save(); err != nil {
		log.Print("unable to write the map:", err)
		return fmt.Errorf("unable to write the map: %w", err)
	}

	log.Print("save finished")
	return nil
}
