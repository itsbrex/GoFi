package request

import (
	"testing"

	"github.com/d-fi/GoFi/internal/livetest"
)

// Harder, Better, Faster, Stronger by Daft Punk
const SNG_ID = "3135556"

func TestInitDeezerAPI(t *testing.T) {
	livetest.RequireDeezer(t)

	session, err := InitDeezerAPI(livetest.DeezerARL())
	if err != nil {
		t.Fatalf("Error initializing Deezer API: %v", err)
	}

	if session == "" {
		t.Error("Session is empty")
	}

	t.Logf("Deezer API session: %s", session)

}
