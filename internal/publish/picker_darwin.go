package publish

import "shareportlite/internal/macos"

func chooseNativePaths(name string, folder, multiple bool) ([]string, error) {
	return macos.ChoosePaths(name, folder, multiple)
}
