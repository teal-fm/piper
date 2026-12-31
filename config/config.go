package config

import (
	"errors"
	"log"
	"strings"

	"github.com/joho/godotenv"
	"github.com/spf13/viper"
)

// Load initializes the configuration with viper
func Load() {
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found or error loading it. Using default values and environment variables.")
	}

	viper.SetDefault("server.port", "8080")
	viper.SetDefault("server.host", "localhost")
	viper.SetDefault("callback.spotify", "http://localhost:8080/callback/spotify")
	viper.SetDefault("spotify.auth_url", "https://accounts.spotify.com/authorize")
	viper.SetDefault("spotify.token_url", "https://accounts.spotify.com/api/token")
	viper.SetDefault("spotify.scopes", "user-read-currently-playing user-read-email")
	viper.SetDefault("tracker.interval", 30)
	viper.SetDefault("db.path", "./data/piper.db")

	// Feature toggles for music services (default to true for backwards compatibility)
	viper.SetDefault("enable_spotify", true)
	viper.SetDefault("enable_lastfm", true)
	viper.SetDefault("enable_listenbrainz", true)
	viper.SetDefault("enable_applemusic", true)
	viper.SetDefault("listenbrainz.api_url", "https://api.listenbrainz.org")
	viper.SetDefault("listenbrainz.interval_seconds", 30)
	viper.SetDefault("listenbrainz.live_url", "")

	// Apple Music defaults
	viper.SetDefault("applemusic.team_id", "")
	viper.SetDefault("applemusic.key_id", "")
	viper.SetDefault("applemusic.private_key_path", "./AM_AUTHKEY.p8")

	// server metadata
	viper.SetDefault("server.root_url", "http://localhost:8080")
	viper.SetDefault("atproto.metadata_url", "http://localhost:8080/metadata")
	viper.SetDefault("atproto.callback_url", "/metadata")

	viper.AutomaticEnv()

	// Support APPLE_MUSIC_* env var aliases
	_ = viper.BindEnv("applemusic.team_id", "APPLE_MUSIC_TEAM_ID")
	_ = viper.BindEnv("applemusic.key_id", "APPLE_MUSIC_KEY_ID")
	_ = viper.BindEnv("applemusic.private_key_path", "APPLE_MUSIC_PRIVATE_KEY_PATH")

	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	viper.AddConfigPath("./config")
	viper.AddConfigPath(".")

	if err := viper.ReadInConfig(); err != nil {
		var configFileNotFoundError viper.ConfigFileNotFoundError
		if !errors.As(err, &configFileNotFoundError) {
			log.Fatalf("Error reading config file: %v", err)
		}
		log.Println("Config file not found, using default values and environment variables")
	} else {
		log.Println("Using config file:", viper.ConfigFileUsed())
	}

	// No required music service settings - all services are optional
	// Services will be enabled based on feature toggles and available credentials
}
