package models

import "testing"

func TestListenBrainzConvertToTrackURLFields(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	t.Run("empty spotify_id does not overwrite origin_url or service", func(t *testing.T) {
		p := ListenBrainzPayload{
			TrackMetadata: ListenBrainzTrackMetadata{
				ArtistName: "Artist",
				TrackName:  "Track",
				AdditionalInfo: &ListenBrainzAdditionalInfo{
					OriginURL: strPtr("https://bandcamp.com/track/example"),
					SpotifyID: strPtr(""),
				},
			},
		}
		got := p.ConvertToTrack()
		if got.URL != "https://bandcamp.com/track/example" {
			t.Fatalf("URL = %q, want origin_url preserved", got.URL)
		}
		if got.ServiceBaseUrl != "bandcamp.com" {
			t.Fatalf("ServiceBaseUrl = %q, want bandcamp.com", got.ServiceBaseUrl)
		}
	})

	t.Run("empty lastfm and youtube fields do not produce broken URLs", func(t *testing.T) {
		p := ListenBrainzPayload{
			TrackMetadata: ListenBrainzTrackMetadata{
				ArtistName: "Artist",
				TrackName:  "Track",
				AdditionalInfo: &ListenBrainzAdditionalInfo{
					LastFMTrackURL: strPtr("   "),
					YoutubeID:      strPtr(""),
				},
			},
		}
		got := p.ConvertToTrack()
		if got.URL != "" {
			t.Fatalf("URL = %q, want empty", got.URL)
		}
		if got.ServiceBaseUrl != "listenbrainz" {
			t.Fatalf("ServiceBaseUrl = %q, want listenbrainz", got.ServiceBaseUrl)
		}
	})

	t.Run("spotify URI and full youtube URL are normalized without double prefix", func(t *testing.T) {
		spotifyPayload := ListenBrainzPayload{
			TrackMetadata: ListenBrainzTrackMetadata{
				ArtistName: "Artist",
				TrackName:  "Track",
				AdditionalInfo: &ListenBrainzAdditionalInfo{
					SpotifyID: strPtr("spotify:track:4cOdK2wGLETKBW3PvgPWqT"),
				},
			},
		}
		gotSpotify := spotifyPayload.ConvertToTrack()
		if gotSpotify.URL != "https://open.spotify.com/track/4cOdK2wGLETKBW3PvgPWqT" {
			t.Fatalf("spotify URL = %q, want normalized track URL", gotSpotify.URL)
		}

		ytPayload := ListenBrainzPayload{
			TrackMetadata: ListenBrainzTrackMetadata{
				ArtistName: "Artist",
				TrackName:  "Track",
				AdditionalInfo: &ListenBrainzAdditionalInfo{
					YoutubeID: strPtr("https://www.youtube.com/watch?v=dQw4w9WgXcQ"),
				},
			},
		}
		gotYT := ytPayload.ConvertToTrack()
		if gotYT.URL != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" {
			t.Fatalf("youtube URL = %q, want original full URL", gotYT.URL)
		}
	})
}
