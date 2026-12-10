package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
	"github.com/teal-fm/piper/service/musicbrainz"
	"github.com/teal-fm/piper/service/playingnow"
	"github.com/teal-fm/piper/session"
)

func lastfmCompatTestHandler(t *testing.T, database *db.DB) http.HandlerFunc {
	t.Helper()
	sessionManager := session.NewSessionManager(database)
	return apiLastfmCompatHandler(database, sessionManager, nil, nil, nil)
}

func lastfmCompatRequest(method string, values url.Values) *http.Request {
	if values == nil {
		values = url.Values{}
	}
	if method != "" {
		values.Set("method", method)
	}
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/2.0/", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func decodeJSONResponse(t *testing.T, recorder *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(recorder.Body.Bytes(), target); err != nil {
		t.Fatalf("failed to decode JSON response %q: %v", recorder.Body.String(), err)
	}
}

func TestLastfmCompatAuthTokenAndSession(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	if err := database.AddLastFMUsername(userID, "test-listener"); err != nil {
		t.Fatalf("failed to link Last.fm username: %v", err)
	}

	handler := lastfmCompatTestHandler(t, database)

	tokenRequest := lastfmCompatRequest("auth.getToken", url.Values{
		"api_key": {apiKey},
		"format":  {"json"},
	})
	tokenRecorder := httptest.NewRecorder()
	handler(tokenRecorder, tokenRequest)

	if tokenRecorder.Code != http.StatusOK {
		t.Fatalf("expected token status 200, got %d: %s", tokenRecorder.Code, tokenRecorder.Body.String())
	}
	var tokenResponse lastfmJSONTokenResponse
	decodeJSONResponse(t, tokenRecorder, &tokenResponse)
	if tokenResponse.Token != apiKey {
		t.Fatalf("expected token %q, got %q", apiKey, tokenResponse.Token)
	}

	sessionRequest := lastfmCompatRequest("auth.getSession", url.Values{
		"api_key": {apiKey},
		"token":   {tokenResponse.Token},
		"format":  {"json"},
	})
	sessionRecorder := httptest.NewRecorder()
	handler(sessionRecorder, sessionRequest)

	if sessionRecorder.Code != http.StatusOK {
		t.Fatalf("expected session status 200, got %d: %s", sessionRecorder.Code, sessionRecorder.Body.String())
	}
	var sessionResponse lastfmJSONSessionResponse
	decodeJSONResponse(t, sessionRecorder, &sessionResponse)
	if sessionResponse.Session.Key != apiKey {
		t.Fatalf("expected session key %q, got %q", apiKey, sessionResponse.Session.Key)
	}
	if sessionResponse.Session.Name != "test-listener" {
		t.Fatalf("expected session name %q, got %q", "test-listener", sessionResponse.Session.Name)
	}
}

func TestLastfmCompatScrobbleJSONBatch(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("track.scrobble", url.Values{
		"sk":             {apiKey},
		"format":         {"json"},
		"artist[0]":      {"Daft Punk"},
		"track[0]":       {"One More Time"},
		"album[0]":       {"Discovery"},
		"timestamp[0]":   {"1704067200"},
		"duration[0]":    {"320"},
		"mbid[0]":        {"98255a8c-017a-4bc7-8dd6-1fa36124572b"},
		"artist[1]":      {"The Beatles"},
		"track[1]":       {"Hey Jude"},
		"timestamp[1]":   {"1704067300"},
		"albumArtist[1]": {"The Beatles"},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}

	var response struct {
		Scrobbles struct {
			Attr struct {
				Accepted int `json:"accepted"`
				Ignored  int `json:"ignored"`
			} `json:"@attr"`
			Scrobble []lastfmJSONScrobble `json:"scrobble"`
		} `json:"scrobbles"`
	}
	decodeJSONResponse(t, recorder, &response)

	if response.Scrobbles.Attr.Accepted != 2 {
		t.Fatalf("expected 2 accepted scrobbles, got %d", response.Scrobbles.Attr.Accepted)
	}
	if response.Scrobbles.Attr.Ignored != 0 {
		t.Fatalf("expected 0 ignored scrobbles, got %d", response.Scrobbles.Attr.Ignored)
	}
	if len(response.Scrobbles.Scrobble) != 2 {
		t.Fatalf("expected 2 scrobble results, got %d", len(response.Scrobbles.Scrobble))
	}
	if response.Scrobbles.Scrobble[0].Track.Text != "One More Time" {
		t.Fatalf("unexpected first track %q", response.Scrobbles.Scrobble[0].Track.Text)
	}
	if response.Scrobbles.Scrobble[0].IgnoredMessage.Code != "0" {
		t.Fatalf("expected accepted ignored message code 0, got %q", response.Scrobbles.Scrobble[0].IgnoredMessage.Code)
	}

	tracks, err := database.GetRecentTracks(userID, 10)
	if err != nil {
		t.Fatalf("failed to load saved tracks: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("expected 2 saved tracks, got %d", len(tracks))
	}
	if tracks[1].Name != "One More Time" {
		t.Fatalf("expected first saved track to be One More Time, got %q", tracks[1].Name)
	}
	if tracks[1].DurationMs != 320000 {
		t.Fatalf("expected duration 320000ms, got %d", tracks[1].DurationMs)
	}
	if tracks[1].RecordingMBID == nil || *tracks[1].RecordingMBID != "98255a8c-017a-4bc7-8dd6-1fa36124572b" {
		t.Fatalf("expected recording MBID to be saved")
	}
}

func TestLastfmCompatScrobbleXMLByDefault(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("track.scrobble", url.Values{
		"api_key":      {apiKey},
		"artist[0]":    {"Aphex Twin"},
		"track[0]":     {"Xtal"},
		"timestamp[0]": {"1704067200"},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "xml") {
		t.Fatalf("expected XML content type, got %q", contentType)
	}

	var response struct {
		XMLName   xml.Name `xml:"lfm"`
		Status    string   `xml:"status,attr"`
		Scrobbles struct {
			Accepted int `xml:"accepted,attr"`
			Ignored  int `xml:"ignored,attr"`
			Scrobble []struct {
				Track struct {
					Text string `xml:",chardata"`
				} `xml:"track"`
				Timestamp int64 `xml:"timestamp"`
			} `xml:"scrobble"`
		} `xml:"scrobbles"`
	}
	if err := xml.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to decode XML response %q: %v", recorder.Body.String(), err)
	}
	if response.Status != "ok" {
		t.Fatalf("expected status ok, got %q", response.Status)
	}
	if response.Scrobbles.Accepted != 1 {
		t.Fatalf("expected 1 accepted scrobble, got %d", response.Scrobbles.Accepted)
	}
	if len(response.Scrobbles.Scrobble) != 1 || response.Scrobbles.Scrobble[0].Track.Text != "Xtal" {
		t.Fatalf("unexpected XML scrobbles: %+v", response.Scrobbles.Scrobble)
	}
	if response.Scrobbles.Scrobble[0].Timestamp != 1704067200 {
		t.Fatalf("unexpected XML timestamp %d", response.Scrobbles.Scrobble[0].Timestamp)
	}

	tracks, err := database.GetRecentTracks(userID, 10)
	if err != nil {
		t.Fatalf("failed to load saved tracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("expected 1 saved track, got %d", len(tracks))
	}
}

func TestLastfmCompatScrobbleRetryIsIdempotent(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	values := url.Values{
		"sk":           {apiKey},
		"format":       {"json"},
		"artist[0]":    {"Burial"},
		"track[0]":     {"Archangel"},
		"timestamp[0]": {"1704067200"},
	}

	for attempt := 0; attempt < 2; attempt++ {
		recorder := httptest.NewRecorder()
		handler(recorder, lastfmCompatRequest("track.scrobble", values))
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d: expected status 200, got %d: %s", attempt, recorder.Code, recorder.Body.String())
		}
		var response struct {
			Scrobbles struct {
				Attr struct {
					Accepted int `json:"accepted"`
				} `json:"@attr"`
			} `json:"scrobbles"`
		}
		decodeJSONResponse(t, recorder, &response)
		if response.Scrobbles.Attr.Accepted != 1 {
			t.Fatalf("attempt %d: expected duplicate to be accepted, got %d", attempt, response.Scrobbles.Attr.Accepted)
		}
	}

	tracks, err := database.GetRecentTracks(userID, 10)
	if err != nil {
		t.Fatalf("failed to load saved tracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("expected retry to store one track, got %d", len(tracks))
	}
}

func TestLastfmCompatScrobbleIgnoresIncompleteScrobbles(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("track.scrobble", url.Values{
		"sk":           {apiKey},
		"format":       {"json"},
		"artist[0]":    {"Missing Timestamp"},
		"track[0]":     {"No Date"},
		"track[1]":     {"No Artist"},
		"timestamp[1]": {"1704067200"},
		"artist[2]":    {"Future Artist"},
		"track[2]":     {"Future Track"},
		"timestamp[2]": {strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Scrobbles struct {
			Attr struct {
				Accepted int `json:"accepted"`
				Ignored  int `json:"ignored"`
			} `json:"@attr"`
			Scrobble []lastfmJSONScrobble `json:"scrobble"`
		} `json:"scrobbles"`
	}
	decodeJSONResponse(t, recorder, &response)
	if response.Scrobbles.Attr.Accepted != 0 || response.Scrobbles.Attr.Ignored != 3 {
		t.Fatalf("expected 0 accepted and 3 ignored, got %+v", response.Scrobbles.Attr)
	}
	if response.Scrobbles.Scrobble[0].IgnoredMessage.Code != "3" {
		t.Fatalf("expected missing timestamp to be ignored with code 3, got %q", response.Scrobbles.Scrobble[0].IgnoredMessage.Code)
	}
	if response.Scrobbles.Scrobble[1].IgnoredMessage.Code != "1" {
		t.Fatalf("expected missing artist to be ignored with code 1, got %q", response.Scrobbles.Scrobble[1].IgnoredMessage.Code)
	}
	if response.Scrobbles.Scrobble[2].IgnoredMessage.Code != "4" {
		t.Fatalf("expected future timestamp to be ignored with code 4, got %q", response.Scrobbles.Scrobble[2].IgnoredMessage.Code)
	}
}

func TestLastfmCompatRejectsTooManyScrobbles(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	values := url.Values{
		"sk":     {apiKey},
		"format": {"json"},
	}
	timestamp := strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	for i := 0; i <= lastfmMaxScrobblesPerRequest; i++ {
		values.Set(fmt.Sprintf("artist[%d]", i), "Artist")
		values.Set(fmt.Sprintf("track[%d]", i), "Track")
		values.Set(fmt.Sprintf("timestamp[%d]", i), timestamp)
	}

	recorder := httptest.NewRecorder()
	handler(recorder, lastfmCompatRequest("track.scrobble", values))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response lastfmJSONErrorResponse
	decodeJSONResponse(t, recorder, &response)
	if response.Error != lastfmErrInvalidParams {
		t.Fatalf("expected error code %d, got %d", lastfmErrInvalidParams, response.Error)
	}
}

func TestLastfmCompatRejectsInvalidCredentials(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	tests := []struct {
		name         string
		values       url.Values
		expectedCode int
	}{
		{
			name: "missing key",
			values: url.Values{
				"artist[0]":    {"A"},
				"track[0]":     {"B"},
				"timestamp[0]": {"1704067200"},
			},
			expectedCode: lastfmErrInvalidAPIKey,
		},
		{
			name: "invalid session key",
			values: url.Values{
				"sk":           {"not-a-key"},
				"artist[0]":    {"A"},
				"track[0]":     {"B"},
				"timestamp[0]": {"1704067200"},
			},
			expectedCode: lastfmErrInvalidSession,
		},
		{
			name: "invalid api key",
			values: url.Values{
				"api_key":      {"not-a-key"},
				"artist[0]":    {"A"},
				"track[0]":     {"B"},
				"timestamp[0]": {"1704067200"},
			},
			expectedCode: lastfmErrInvalidAPIKey,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.values.Set("method", "track.scrobble")
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/2.0/", strings.NewReader(test.values.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			handler(recorder, request)

			if recorder.Code != http.StatusForbidden {
				t.Fatalf("expected status 403, got %d: %s", recorder.Code, recorder.Body.String())
			}
			var xmlResponse lastfmXMLErrorResponse
			if err := xml.Unmarshal(recorder.Body.Bytes(), &xmlResponse); err != nil {
				t.Fatalf("failed to decode error response %q: %v", recorder.Body.String(), err)
			}
			if xmlResponse.Error.Code != test.expectedCode {
				t.Fatalf("expected error code %d, got %d", test.expectedCode, xmlResponse.Error.Code)
			}
		})
	}

	// JSON errors follow Last.fm's {"error": code, "message": ...} shape.
	jsonRequest := lastfmCompatRequest("track.scrobble", url.Values{
		"format":       {"json"},
		"artist[0]":    {"A"},
		"track[0]":     {"B"},
		"timestamp[0]": {"1704067200"},
	})
	jsonRecorder := httptest.NewRecorder()
	handler(jsonRecorder, jsonRequest)
	if jsonRecorder.Code != http.StatusForbidden {
		t.Fatalf("expected JSON error status 403, got %d: %s", jsonRecorder.Code, jsonRecorder.Body.String())
	}
	var jsonError lastfmJSONErrorResponse
	decodeJSONResponse(t, jsonRecorder, &jsonError)
	if jsonError.Error != lastfmErrInvalidAPIKey {
		t.Fatalf("expected JSON error code %d, got %d", lastfmErrInvalidAPIKey, jsonError.Error)
	}

	// A valid key supplied through the Authorization header is accepted.
	request := lastfmCompatRequest("track.updateNowPlaying", url.Values{
		"artist": {"A"},
		"track":  {"B"},
	})
	request.Header.Set("Authorization", "Bearer "+apiKey)
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("expected Authorization auth to succeed, got %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestLastfmCompatUpdateNowPlaying(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("track.updateNowPlaying", url.Values{
		"sk":       {apiKey},
		"format":   {"json"},
		"artist":   {"Floating Points"},
		"track":    {"Promises"},
		"album":    {"Promises"},
		"duration": {"285"},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response lastfmJSONNowPlayingResponse
	decodeJSONResponse(t, recorder, &response)
	if response.NowPlaying.Track.Text != "Promises" {
		t.Fatalf("unexpected now playing track %q", response.NowPlaying.Track.Text)
	}
	if response.NowPlaying.Artist.Text != "Floating Points" {
		t.Fatalf("unexpected now playing artist %q", response.NowPlaying.Artist.Text)
	}
	if response.NowPlaying.Album.Text != "Promises" {
		t.Fatalf("unexpected now playing album %q", response.NowPlaying.Album.Text)
	}
}

func TestLastfmCompatUnknownMethod(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("user.getInfo", url.Values{
		"api_key": {apiKey},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response lastfmXMLErrorResponse
	if err := xml.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if response.Error.Code != lastfmErrInvalidMethod {
		t.Fatalf("expected error code %d, got %d", lastfmErrInvalidMethod, response.Error.Code)
	}
}

func TestLastfmCompatScrobbleDurationsAreBounded(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	request := lastfmCompatRequest("track.scrobble", url.Values{
		"sk":           {apiKey},
		"format":       {"json"},
		"artist[0]":    {"Huge Duration"},
		"track[0]":     {"Overflow"},
		"timestamp[0]": {"1704067200"},
		"duration[0]":  {"9223372036854776"},
		"artist[1]":    {"Normal Duration"},
		"track[1]":     {"Fine"},
		"timestamp[1]": {"1704067300"},
		"duration[1]":  {"320"},
	})
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}

	tracks, err := database.GetRecentTracks(userID, 10)
	if err != nil {
		t.Fatalf("failed to load saved tracks: %v", err)
	}
	durations := make(map[string]int64, len(tracks))
	for _, track := range tracks {
		durations[track.Name] = track.DurationMs
	}
	if durations["Overflow"] != 0 {
		t.Fatalf("expected overflowing duration to be dropped, got %d", durations["Overflow"])
	}
	if durations["Fine"] != 320000 {
		t.Fatalf("expected valid duration 320000ms, got %d", durations["Fine"])
	}
}

func TestLastfmCompatDirectScrobblesDoNotMovePollerWatermark(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	userID, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	polledAt := time.Unix(1704067200, 0).UTC()
	if _, err := database.SaveTrack(userID, db.SourceLastfm, &models.Track{
		Name:      "Polled Track",
		Artist:    []models.Artist{{Name: "Polled Artist"}},
		Timestamp: polledAt,
	}); err != nil {
		t.Fatalf("failed to save polled track: %v", err)
	}

	scrobbledAt := time.Unix(1704070000, 0).UTC()
	recorder := httptest.NewRecorder()
	handler(recorder, lastfmCompatRequest("track.scrobble", url.Values{
		"sk":           {apiKey},
		"format":       {"json"},
		"artist[0]":    {"Direct Artist"},
		"track[0]":     {"Direct Track"},
		"timestamp[0]": {strconv.FormatInt(scrobbledAt.Unix(), 10)},
	}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}

	pollerWatermark, err := database.GetLastKnownTimestamp(userID, db.SourceLastfm)
	if err != nil {
		t.Fatalf("failed to read poller watermark: %v", err)
	}
	if pollerWatermark == nil || !pollerWatermark.Equal(polledAt) {
		t.Fatalf("poller watermark moved to %v, want %v", pollerWatermark, polledAt)
	}

	compatWatermark, err := database.GetLastKnownTimestamp(userID, db.SourceLastfmCompat)
	if err != nil {
		t.Fatalf("failed to read compat watermark: %v", err)
	}
	if compatWatermark == nil || !compatWatermark.Equal(scrobbledAt) {
		t.Fatalf("compat watermark = %v, want %v", compatWatermark, scrobbledAt)
	}
}

func TestLastfmCompatRejectsGETForWriteMethods(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	values := url.Values{
		"method":       {"track.scrobble"},
		"sk":           {apiKey},
		"artist[0]":    {"GET Artist"},
		"track[0]":     {"GET Track"},
		"timestamp[0]": {"1704067200"},
	}
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/2.0/?"+values.Encode(), nil)
	recorder := httptest.NewRecorder()
	handler(recorder, request)

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected status 405, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response lastfmXMLErrorResponse
	if err := xml.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if response.Error.Code != lastfmErrInvalidMethod {
		t.Fatalf("expected error code %d, got %d", lastfmErrInvalidMethod, response.Error.Code)
	}

	// auth methods still work over GET.
	tokenRequest := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/2.0/?method=auth.getToken&api_key="+url.QueryEscape(apiKey)+"&format=json", nil)
	tokenRecorder := httptest.NewRecorder()
	handler(tokenRecorder, tokenRequest)
	if tokenRecorder.Code != http.StatusOK {
		t.Fatalf("expected auth.getToken over GET to succeed, got %d: %s", tokenRecorder.Code, tokenRecorder.Body.String())
	}
}

func TestLastfmCompatMobileSession(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	recorder := httptest.NewRecorder()
	handler(recorder, lastfmCompatRequest("auth.getMobileSession", url.Values{
		"api_key":  {apiKey},
		"username": {"listener"},
		"password": {"ignored"},
		"format":   {"json"},
	}))

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var response lastfmJSONSessionResponse
	decodeJSONResponse(t, recorder, &response)
	if response.Session.Key != apiKey {
		t.Fatalf("expected session key %q, got %q", apiKey, response.Session.Key)
	}
}

func TestLastfmCompatUpdateNowPlayingWithService(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	sessionManager := session.NewSessionManager(database)
	handler := apiLastfmCompatHandler(database, sessionManager, nil, nil, playingnow.NewPlayingNowService(database, nil, nil))

	recorder := httptest.NewRecorder()
	handler(recorder, lastfmCompatRequest("track.updateNowPlaying", url.Values{
		"sk":       {apiKey},
		"artist":   {"Aphex Twin"},
		"track":    {"Xtal"},
		"duration": {"293"},
		"format":   {"json"},
	}))

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestLastfmCompatScrobbleWithClientMBIDHydratesMissingFields(t *testing.T) {
	const (
		recordingMBID = "662ec667-2102-41a2-a9e0-3b46da7af447"
		trackMBID     = "13aad640-66c8-41d8-86bc-5e5719fccff3"
	)

	for _, tc := range []struct {
		name      string
		inputMBID string
		wantQuery string
	}{
		{name: "recording MBID", inputMBID: recordingMBID, wantQuery: "rid:" + recordingMBID},
		{name: "track MBID", inputMBID: trackMBID, wantQuery: "tid:" + trackMBID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := setupTestDB(t)
			defer database.Close()

			userID, apiKey := createTestUser(t, database)
			sessionManager := session.NewSessionManager(database)

			mbService := musicbrainz.NewMusicBrainzService(database)
			mbService.SetHTTPTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/ws/2/recording" && strings.Contains(r.URL.Query().Get("query"), tc.wantQuery) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body: io.NopCloser(strings.NewReader(`{
							"recordings":[{
								"id":"` + recordingMBID + `",
								"title":"Raven Sky",
								"score":100,
								"length":252000,
								"isrcs":["JPPO02603857"],
								"artist-credit":[{"name":"Ado","artist":{"id":"e134b52f-2e9e-4734-9bc3-bea9648d1fa1","name":"Ado"}}],
								"releases":[{
									"id":"99cc17f3-3d4e-4cf7-9569-1a84ac1f9658",
									"title":"Raven Sky",
									"status":"Official",
									"date":"2026-10-15",
									"release-group":{"id":"8b8ed50b-ab91-4847-842b-6cc0a7b15659","title":"Raven Sky","primary-type":"Single"}
								}]
							}]
						}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"recordings":[]}`)),
				}, nil
			}))

			handler := apiLastfmCompatHandler(database, sessionManager, nil, mbService, nil)
			recorder := httptest.NewRecorder()
			handler(recorder, lastfmCompatRequest("track.scrobble", url.Values{
				"sk":           {apiKey},
				"format":       {"json"},
				"artist[0]":    {"Ado"},
				"track[0]":     {"Raven Sky"},
				"album[0]":     {"Raven Sky"},
				"mbid[0]":      {tc.inputMBID},
				"timestamp[0]": {"1704067200"},
			}))
			if recorder.Code != http.StatusOK {
				t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
			}

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				plays, err := database.ListUnpublishedPlays(userID, 10, 0)
				if err == nil && len(plays) == 1 && plays[0].Attempts >= 1 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			tracks, err := database.GetRecentTracks(userID, 10)
			if err != nil {
				t.Fatalf("failed to load saved tracks: %v", err)
			}
			if len(tracks) != 1 {
				t.Fatalf("expected 1 saved track, got %d", len(tracks))
			}
			got := tracks[0]
			if got.RecordingMBID == nil || *got.RecordingMBID != recordingMBID {
				t.Fatalf("got RecordingMBID=%v, want %s", got.RecordingMBID, recordingMBID)
			}
			if got.ReleaseMBID == nil || *got.ReleaseMBID != "99cc17f3-3d4e-4cf7-9569-1a84ac1f9658" {
				t.Fatalf("got ReleaseMBID=%v, want 99cc17f3-3d4e-4cf7-9569-1a84ac1f9658", got.ReleaseMBID)
			}
			if len(got.Artist) != 1 || got.Artist[0].MBID == nil || *got.Artist[0].MBID != "e134b52f-2e9e-4734-9bc3-bea9648d1fa1" {
				t.Fatalf("got Artist=%+v, want Ado MBID", got.Artist)
			}
			if got.ISRC != "JPPO02603857" {
				t.Fatalf("got ISRC=%q, want JPPO02603857", got.ISRC)
			}
			if got.DurationMs != 252000 {
				t.Fatalf("got DurationMs=%d, want 252000", got.DurationMs)
			}
		})
	}
}

func TestLastfmCompatCaseInsensitiveMethod(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	recorder := httptest.NewRecorder()
	handler(recorder, lastfmCompatRequest("track.Scrobble", url.Values{
		"sk":           {apiKey},
		"format":       {"json"},
		"artist[0]":    {"Ado"},
		"track[0]":     {"Raven Sky"},
		"timestamp[0]": {"1704067200"},
	}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestLastfmCompatKeyFallbackAcrossParams(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()

	_, apiKey := createTestUser(t, database)
	handler := lastfmCompatTestHandler(t, database)

	t.Run("scrobble falls back from placeholder sk to valid api_key", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		handler(recorder, lastfmCompatRequest("track.scrobble", url.Values{
			"sk":           {"placeholder-session"},
			"api_key":      {apiKey},
			"format":       {"json"},
			"artist[0]":    {"Ado"},
			"track[0]":     {"Usseewa"},
			"timestamp[0]": {"1704067200"},
		}))
		if recorder.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("getSession falls back from placeholder token to valid api_key", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		handler(recorder, lastfmCompatRequest("auth.getSession", url.Values{
			"token":   {"client-token"},
			"api_key": {apiKey},
			"format":  {"json"},
		}))
		if recorder.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
		}
		var response lastfmJSONSessionResponse
		decodeJSONResponse(t, recorder, &response)
		if response.Session.Key != apiKey {
			t.Fatalf("expected session key %q, got %q", apiKey, response.Session.Key)
		}
	})

	t.Run("falls back from placeholder params to valid Authorization header", func(t *testing.T) {
		req := lastfmCompatRequest("track.updateNowPlaying", url.Values{
			"sk":      {"placeholder-session"},
			"api_key": {"placeholder-api-key"},
			"artist":  {"Ado"},
			"track":   {"Usseewa"},
			"format":  {"json"},
		})
		req.Header.Set("Authorization", "Bearer "+apiKey)
		recorder := httptest.NewRecorder()
		handler(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d: %s", recorder.Code, recorder.Body.String())
		}
	})
}
