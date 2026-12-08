package cmd

import (
	"strings"

	"github.com/d-fi/GoFi/internal/models"
)

// joinArtistNames combines artist names into a comma-separated string
func joinArtistNames(artists []models.Artist) string {
	if len(artists) == 0 {
		return "Unknown Artist"
	}

	names := make([]string, 0, len(artists))
	for _, artist := range artists {
		if artist.Name != "" {
			names = append(names, artist.Name)
		}
	}

	if len(names) == 0 {
		return "Unknown Artist"
	}

	return strings.Join(names, ", ")
}
