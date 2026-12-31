# piper

#### what is piper?

piper is a teal-fm tool that will be used to scrape user data from variety of
music providers.

#### why doesn't it work?

well its just a work in progress... we build in the open!

## setup

It is recommend to have port forward url while working with piper. Development or running from docker because of external callbacks.

You have a couple of options

1. Setup the traditional port forward on your router
2. Use a tool like [ngrok](https://ngrok.com/) with the command `ngrok http 8080` or [Cloudflare tunnels](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/get-started/create-remote-tunnel/) (follow the 2a. portion of the guide when you get to that point)

Either way make note of what the publicly accessible domain name is for setting up env variables. It will be something like `https://piper.teal.fm` that you can access publicly

When running publicly, anyone with an ATProto account will be able to login to the instance. If this is not desired, use the `ALLOWED_DIDS` environment variable to restrict the accounts that can login. See further below for more details.

#### env variables

Copy [.env.template](.env.template) and name it [.env](.env)

This is a break down of what each env variable is and what it may look like

**_breaking piper/v0.0.2 changes env_**

You now have to bring your own private key to run piper. Can do this via goat `goat key generate -t P-256`. You want the one that is labeled under "Secret Key (Multibase Syntax): save this securely (eg, add to password manager)"

- `ATPROTO_CLIENT_SECRET_KEY` - Private key for oauth confidential client. This can be generated via goat `goat key generate -t P-256`
- `ATPROTO_CLIENT_SECRET_KEY_ID` - Key ID for oauth confidential client. This needs to be persistent and unique, can use a timestamp. Here's one for you: `1758199756`

- `SERVER_PORT` - The port piper is hosted on
- `SERVER_HOST` - The server host. `localhost` is fine here, or `0.0.0.0` for docker
- `SERVER_ROOT_URL` - This needs to be the pubically accessible url created in [Setup](#setup). Like `https://piper.teal.fm`

- `ENABLE_SPOTIFY` - Enables Spotify integration and validates envs. If your Spotify app has lost API access, set this to `false`: people who linked Spotify are then pointed to another way to record plays instead of being asked to reconnect
- `ENABLE_LASTFM` - Enables Last.fm integration and validates envs
- `ENABLE_LISTENBRAINZ` - Enables ListenBrainz account linking and listen syncing
- `ENABLE_APPLEMUSIC` - Enables Apple Music integration and validates envs

- `SPOTIFY_CLIENT_ID` - Client Id from setup in [Spotify developer dashboard](https://developer.spotify.com/documentation/web-api/tutorials/getting-started)
- `SPOTIFY_CLIENT_SECRET` - Client Secret from setup in [Spotify developer dashboard](https://developer.spotify.com/documentation/web-api/tutorials/getting-started)
- `SPOTIFY_AUTH_URL` - most likely `https://accounts.spotify.com/authorize`
- `SPOTIFY_TOKEN_URL` - most likely `https://accounts.spotify.com/api/token`
- `SPOTIFY_SCOPES` - most likely `user-read-currently-playing user-read-email`
- `CALLBACK_SPOTIFY` - The first part is your publicly accessible domain. So will something like this `https://piper.teal.fm/callback/spotify`

- `ATPROTO_CLIENT_ID` - The first part is your publicly accessible domain. So will something like this `https://piper.teal.fm/oauth-client-metadata.json`
- `ATPROTO_METADATA_URL` - The first part is your publicly accessible domain. So will something like this `https://piper.teal.fm/oauth-client-metadata.json`
- `ATPROTO_CALLBACK_URL` - The first part is your publicly accessible domain. So will something like this `https://piper.teal.fm/callback/atproto`

- `LASTFM_API_KEY` - Your lastfm api key. Can find out how to setup [here](https://www.last.fm/api)

- `LISTENBRAINZ_API_URL` - ListenBrainz API base URL. Defaults to `https://api.listenbrainz.org`
- `LISTENBRAINZ_INTERVAL_SECONDS` - Seconds between ListenBrainz checks. Defaults to `30`
- `LISTENBRAINZ_LIVE_URL` - Follow linked accounts over ListenBrainz's live feed instead of checking each one, for example `wss://listenbrainz.org/socket.io/`. Off by default. The feed isn't part of ListenBrainz's documented API, so check with them before turning it on

- `TRACKER_INTERVAL` - How long between checks to see if the registered users are listening to new music
- `DB_PATH` - Path for the sqlite db. If you are using the docker compose probably want `/db/piper.db` to persist data
- `ALLOWED_DIDS` - Restricts the ATProto accounts that can sign-in to the instance to a specific list of DIDs. Supply full DIDs as a space-separated list (e.g., `ALLOWED_DIDS=did:plc:abcdefg did:web:example.com`).

##### listenbrainz

Open the ListenBrainz card under "Your services" and paste the user token from your
[ListenBrainz settings](https://listenbrainz.org/settings/). Piper validates the token,
links the MusicBrainz username it belongs to, imports the latest 25 listens, and then
polls for completed listens and playing-now updates. ListenBrainz-resolved MusicBrainz
IDs and streaming links are used when they are available.

##### last.fm compatible API

Piper exposes a small Last.fm-compatible scrobbling API at `/2.0/` for clients that
can be pointed at a self-hosted server. It supports `track.scrobble`,
`track.updateNowPlaying`, `auth.getToken`, `auth.getSession`, and
`auth.getMobileSession`. This is a compatibility shim for those methods, not a
complete Last.fm API implementation, and it has not been validated end to end
against a specific client.

Create an API key under **API keys** in Piper, then use it as both the Last.fm
`api_key` and `sk` (session key) in your client. Keys can also be sent as
`Authorization: Bearer <key>`. Piper ignores `api_sig`; there is no separate
Last.fm application secret. The `auth.*` methods simply echo the piper API key
so clients that require the usual handshake can complete it.

Responses are XML by default, matching Last.fm. Add `format=json` to receive JSON.
`track.*` methods require POST; `auth.*` methods also accept GET. Accepted
scrobbles are stored under their own source, hydrated with MusicBrainz metadata
in the background, and published to the user's PDS. Keeping them separate means
direct submissions do not move the Last.fm poller's import cursor.

The originating service is unknown for direct submissions, so `musicServiceUri`
is omitted from published plays rather than attributed to Last.fm. If you also
link a Last.fm username, note that the Last.fm poller clears now-playing when
Last.fm reports nothing playing, which may clear status set through this
endpoint.

```sh
curl -X POST 'https://piper.example.com/2.0/' \
  -d 'method=track.scrobble' \
  -d 'api_key=<piper-api-key>' \
  -d 'sk=<piper-api-key>' \
  -d 'artist[0]=Daft Punk' \
  -d 'track[0]=One More Time' \
  -d 'album[0]=Discovery' \
  -d 'timestamp[0]=1704067200' \
  -d 'duration[0]=320' \
  -d 'format=json'
```

##### apple music

requires an apple developer account

- `APPLE_MUSIC_TEAM_ID` - Your Apple Developer Account's Team ID, found at `Membership Details` [here](https://developer.apple.com/account)
- `APPLE_MUSIC_KEY_ID` - Your Key ID from the key you made in [Certificates, Identifiers & Profiles](https://developer.apple.com/account/resources/authkeys/list). You'll need to make a Media ID [here](https://developer.apple.com/account/resources/identifiers/list), then link a new key for MediaKit [there](https://developer.apple.com/account/resources/authkeys/list) to your new identifier. Download the private key and save the Key ID here.
- `APPLE_MUSIC_PRIVATE_KEY_PATH` - The path to said private key as mentioned above.

## development

make sure you have your env setup following [the env var setup](#env-variables)

assuming you have go installed and set up properly:

install air:

```
go install github.com/air-verse/air@latest
```

run air:

```
air
```

air should automatically build and run piper, and watch for changes on relevant files.

## tailwindcss

To use tailwindcss you will have to install the tailwindcss cli. This will take the [./pages/static/base.css](./pages/static/base.css) and transform it into a [./pages/static/main.css](./pages/static/main.css)
which is imported on the [./pages/templates/layouts/base.gohtml](./pages/templates/layouts/base.gohtml). When running the dev server tailwindcss will watch for changes and recompile the main.css file.

1. Install tailwindcss cli `npm install tailwindcss @tailwindcss/cli`
2. run `npx @tailwindcss/cli -i ./pages/static/base.css -o ./pages/static/main.css --watch`

#### Lexicon changes

1. Copy the new or changed json schema files to the [lexicon folders](./lexicons)
2. run `go run ./cmd/lexgen`

Go types should be updated and should have the changes to the schemas

#### docker

We also provide a docker compose file to use to run piper locally. There are a few edits to the [.env](.env) to make it run smoother in a container
`SERVER_HOST`- `0.0.0.0`
`DB_PATH` = `/db/piper.db` to persist your piper db through container restarts

Make sure you have docker and docker compose installed, then you can run piper with `PIPER_BUILD_REVISION=$(git rev-parse HEAD) docker compose up --build` to include the commit in its submission agent

#### nix

For local development, the flake provides a dev shell with all dependencies: `nix develop`. You can also run piper directly with `nix run`.

Piper can be installed as a NixOS module. Add the flake to your system configuration:

```nix
# flake.nix
{
  inputs = {
    # ...
    tealfm-piper.url = "github:teal-fm/piper";
  };
  outputs = { self, nixpkgs, tealfm-piper, ... }: {
    nixosConfigurations.nixos = nixpkgs.lib.nixosSystem {
      # ...
      modules = [
        # ...
        ./modules/piper.nix # piper config
        tealfm-piper.nixosModules.default # import piper module
      ];
    };
  };
}
```

Sensitive environment variables (Spotify, ATProto, Last.fm credentials) should be securely managed with a tool like [sops](https://github.com/getsops/sops):

```nix
# modules/piper.nix
{ config, ... }:

{
  sops.secrets.piper = {
    owner = "tealfm-piper";
    group = "tealfm-piper";
    sopsFile = ./sops/piper.env;
    format = "dotenv";
  };

  services.tealfm-piper = {
    enable = true;
    environmentFiles = [ config.sops.secrets.piper.path ];
    settings = {
      SERVER_PORT = 19990;
      SERVER_HOST = "localhost";
      SERVER_ROOT_URL = "https://piper.example.com";
      # Optional: DID allow list
      ALLOWED_DIDS = [ "did:plc:tas6hj2xjrqben5653v5kohk" ];
    };
  };
}
```

See [module.nix](./module.nix) for additional configuration options.

## Failed play submissions

Open **Failed plays** in Piper's navigation to inspect saved plays that have not
been confirmed published. Each entry includes its source, play time, submission
status, attempt count, last attempt time, and last error. Retry an individual play
or the current page of up to 20 plays. Batch retries stop on the first failure.
For `invalid_grant`, log out and sign in again before retrying.

Eligible plays and their pending submissions are saved in one transaction.
Publishing success is tracked separately from `hasStamped`, which still means
that a play met its source's eligibility rules. A retry uses the current OAuth
session and the original saved record key and payload, including the play time.
An interrupted submission can be retried after its two-minute claim expires.
Retries are user-initiated; there is no automatic retry scheduler.

Server logs include `play_submission` events with user ID, play ID, record key,
attempt number, outcome, and a safe error summary. OAuth response bodies and
credentials are not saved in submission errors. HTTP status and actionable
errors such as `invalid_grant` are retained.

Historical tracks saved before submission tracking was introduced have unknown
publishing outcomes. They are not automatically queued or labelled as failures.
Recovering an older gap requires comparing the saved tracks with PDS records
before backfilling, to avoid duplicating successful submissions.

## Releases

See [the release guide](docs/releases.md) for adding changesets, merging release
PRs, and installing versioned Docker images. GitHub releases include a changelog
and installation commands for that exact version. `latest` tracks stable
releases; `main` tracks development builds.
