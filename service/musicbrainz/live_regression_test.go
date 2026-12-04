//go:build live

// Run manually against live MusicBrainz and Deezer APIs:
//
//	go test -tags=live -v -timeout 10m -run TestLiveMusicBrainzRegression ./service/musicbrainz
package musicbrainz

import (
	"strings"
	"testing"
	"time"

	"github.com/teal-fm/piper/models"
)

func hydrateWithTransientRetry(mb *Service, track models.Track) (*models.Track, error) {
	var (
		got *models.Track
		err error
	)
	for attempt := range 3 {
		got, err = HydrateTrack(mb, track)
		if err == nil {
			return got, nil
		}
		msg := err.Error()
		if !strings.Contains(msg, "503") && !strings.Contains(msg, "deadline exceeded") {
			return nil, err
		}
		if attempt < 2 {
			time.Sleep(2 * time.Second)
		}
	}
	return nil, err
}

func TestLiveMusicBrainzRegression(t *testing.T) {
	mb := NewMusicBrainzService(nil)

	tests := []struct {
		name                string
		track               models.Track
		wantRecordingMBID   string
		wantArtistContains  string
		wantAlbumContains   string
		forbidAlbumContains string
		wantISRC            string
		wantMinDurationMs   int64
	}{
		{
			name: "Plastic Love",
			track: models.Track{
				Name:   "Plastic Love",
				Album:  "VARIETY",
				Artist: []models.Artist{{Name: "Mariya Takeuchi"}},
			},
			wantRecordingMBID: "a5efcc7d-b28a-4917-bc4c-a23b6c59dee2",
			wantAlbumContains: "Variety",
		},
		{
			name: "Gangnam Style",
			track: models.Track{
				Name:   "Gangnam Style",
				Artist: []models.Artist{{Name: "PSY"}},
			},
			wantRecordingMBID:   "882ce25d-51b9-4fe5-bbdf-16e661df0822",
			forbidAlbumContains: "LIVE",
			wantISRC:            "USUM71210283",
		},
		{
			name: "Sudno (Boris Ryzhy)",
			track: models.Track{
				Name:   "Sudno (Boris Ryzhy)",
				Album:  "Etazhi",
				Artist: []models.Artist{{Name: "Molchat Doma"}},
			},
			wantRecordingMBID: "59490b41-e948-49ef-82c1-520e17db009f",
		},
		{
			name: "Me and Giuliani Down by the School Yard",
			track: models.Track{
				Name:   "Me and Giuliani Down by the School Yard (A True Story)",
				Album:  "Louden Up Now",
				Artist: []models.Artist{{Name: "!!!"}},
			},
			wantRecordingMBID: "35254d86-41b7-4c2b-b5ca-22a74546e7c4",
			wantAlbumContains: "Louden Up Now",
		},
		{
			name: "Untitled #1 (Vaka)",
			track: models.Track{
				Name:   "Untitled #1 (Vaka)",
				Album:  "( )",
				Artist: []models.Artist{{Name: "Sigur Rós"}},
			},
			wantRecordingMBID: "5f903675-263a-4c92-8183-d86c69d34bcf",
			wantAlbumContains: "( )",
		},
		{
			name: "2 + 2 = 5",
			track: models.Track{
				Name:   "2 + 2 = 5",
				Album:  "Hail to the Thief",
				Artist: []models.Artist{{Name: "Radiohead"}},
			},
			wantRecordingMBID: "14692e9b-8a4f-40ce-b2a4-5ce1a45599bb",
			wantISRC:          "GBAYE0300801",
			wantAlbumContains: "Hail to the Thief",
		},
		{
			name: "Aenema",
			track: models.Track{
				Name:   "Aenema",
				Album:  "Aenima",
				Artist: []models.Artist{{Name: "Tool"}},
			},
			wantRecordingMBID: "261ecb02-10e1-4e24-8279-3fcae702a9b9",
		},
		{
			name: "Joga",
			track: models.Track{
				Name:   "Joga",
				Album:  "Homogenic",
				Artist: []models.Artist{{Name: "Bjork"}},
			},
			wantRecordingMBID: "f4f74344-3145-4e47-952a-8f5613789a44",
			wantAlbumContains: "Homogenic",
		},
		{
			name: "See You Again",
			track: models.Track{
				Name:   "See You Again",
				Album:  "Flower Boy",
				Artist: []models.Artist{{Name: "Tyler, The Creator"}},
			},
			wantRecordingMBID: "e232b26b-2100-4269-9f96-3f3f49c57c2d",
			wantAlbumContains: "Flower Boy",
		},
		{
			name: "September",
			track: models.Track{
				Name:   "September",
				Album:  "The Best of Earth, Wind & Fire, Vol. 1",
				Artist: []models.Artist{{Name: "Earth, Wind & Fire"}},
			},
			wantRecordingMBID:   "661d35c3-6ade-4367-af96-6c2898149906",
			wantAlbumContains:   "The Best of Earth, Wind & Fire",
			forbidAlbumContains: "Allee Willis",
		},
		{
			name: "All Too Well (10 Minute Version)",
			track: models.Track{
				Name:   "All Too Well (10 Minute Version) (Taylor's Version) (From The Vault)",
				Album:  "Red (Taylor's Version)",
				Artist: []models.Artist{{Name: "Taylor Swift"}},
			},
			wantRecordingMBID: "3177689b-8d6f-45a8-bd05-54108ad61e43",
			wantAlbumContains: "Red",
		},
		{
			name: "Love Story (Taylor's Version)",
			track: models.Track{
				Name:   "Love Story (Taylor's Version)",
				Album:  "Fearless (Taylor's Version)",
				Artist: []models.Artist{{Name: "Taylor Swift"}},
			},
			wantRecordingMBID: "fa2973ed-2efd-4fde-85b9-fb83674da8fb",
			wantAlbumContains: "Taylor",
		},
		{
			name: "Ni**as in Paris",
			track: models.Track{
				Name:   "Ni**as in Paris",
				Album:  "Watch The Throne",
				Artist: []models.Artist{{Name: "JAY-Z"}},
			},
			wantRecordingMBID: "87b4dae1-afde-4571-8b9f-adb1276b5596",
			wantAlbumContains: "Watch the Throne",
		},
		{
			name: "untitled 02 | 06.23.2014.",
			track: models.Track{
				Name:   "untitled 02 | 06.23.2014.",
				Album:  "untitled unmastered.",
				Artist: []models.Artist{{Name: "Kendrick Lamar"}},
			},
			wantRecordingMBID: "45ba2286-0e43-4dc4-898e-063b8e12b27a",
			wantAlbumContains: "untitled unmastered.",
		},
		{
			name: "4:44",
			track: models.Track{
				Name:   "4:44",
				Album:  "4:44",
				Artist: []models.Artist{{Name: "JAY-Z"}},
			},
			wantRecordingMBID: "d75571f3-0005-429e-ab44-c6b47b856dd0",
			wantAlbumContains: "4:44",
		},
		{
			name: "YOASOBI Idol",
			track: models.Track{
				Name:   "Idol",
				Album:  "THE BOOK 3",
				Artist: []models.Artist{{Name: "YOASOBI"}},
			},
			wantRecordingMBID: "26e2d619-1091-44ef-b5c3-dd2952d8fdd2",
		},
		{
			name: "Unravel",
			track: models.Track{
				Name:   "Unravel",
				Album:  "Fantastic Magic",
				Artist: []models.Artist{{Name: "TK from Ling tosite sigure"}},
			},
			wantRecordingMBID: "176f48b4-edd8-489f-84ef-b2032bbcee5e",
			wantAlbumContains: "Fantastic Magic",
		},
		{
			name: "BTS Bomnal",
			track: models.Track{
				Name:   "Bomnal",
				Album:  "YOU NEVER WALK ALONE",
				Artist: []models.Artist{{Name: "BTS"}},
			},
			wantRecordingMBID: "9ad58f1e-e977-4599-925f-9fba9f30b48b",
			wantAlbumContains: "You Never Walk Alone",
		},
		{
			name: "Kino Gruppa Krovi",
			track: models.Track{
				Name:   "Gruppa Krovi",
				Album:  "Gruppa Krovi",
				Artist: []models.Artist{{Name: "Kino"}},
			},
			wantRecordingMBID:  "8bb7fd50-377c-4d57-8f8f-c83d00790c16",
			wantArtistContains: "Кино",
		},
		{
			name: "Chaiyya Chaiyya",
			track: models.Track{
				Name:   "Chaiyya Chaiyya",
				Album:  "Dil Se..",
				Artist: []models.Artist{{Name: "Sukhwinder Singh"}},
			},
			wantRecordingMBID: "8ed86b84-bb30-46f2-b527-1855c7d44812",
		},
		{
			name: "Accordion",
			track: models.Track{
				Name:   "Accordion",
				Album:  "Madvillainy",
				Artist: []models.Artist{{Name: "MF DOOM"}},
			},
			wantRecordingMBID:  "9ef2742a-4210-43d8-8879-7b1b99ba3536",
			wantArtistContains: "Madvillain",
			wantAlbumContains:  "Madvillainy",
		},
		{
			name: "Bury the Light",
			track: models.Track{
				Name:   "Bury the Light",
				Artist: []models.Artist{{Name: "Casey Edwards"}},
			},
			wantRecordingMBID: "0578c31a-4ab4-4181-b05d-1a0a62e49bec",
		},
		{
			name: "Titi Me Pregunto",
			track: models.Track{
				Name:   "Titi Me Pregunto",
				Album:  "Un Verano Sin Ti",
				Artist: []models.Artist{{Name: "Bad Bunny"}},
			},
			wantRecordingMBID: "f094b32c-d8ec-46a0-a1b6-b4f3a9fc8d83",
			wantAlbumContains: "Un verano sin ti",
		},
		{
			name: "Clair de lune",
			track: models.Track{
				Name:   "Clair de lune",
				Artist: []models.Artist{{Name: "Claude Debussy"}},
			},
			wantRecordingMBID: "67a2537d-1084-4942-9b8b-6e86f95b3883",
		},
		{
			name: "Yo-Yo Ma Cello Suite",
			track: models.Track{
				Name:   "Cello Suite No. 1 in G Major, BWV 1007: I. Prélude",
				Album:  "Six Evolutions - Bach: Cello Suites",
				Artist: []models.Artist{{Name: "Yo-Yo Ma"}},
			},
			wantRecordingMBID: "0eafbcad-14ee-4a0e-99fa-7d1296b72962",
			wantISRC:          "USQX91801089",
			wantAlbumContains: "Six Evolutions",
		},
		{
			name: "Gymnopedie No. 1",
			track: models.Track{
				Name:   "Gymnopédie No. 1",
				Artist: []models.Artist{{Name: "Erik Satie"}},
			},
			wantArtistContains: "Erik Satie",
			wantMinDurationMs:  120000,
		},
		{
			name: "Kate Bush Pi",
			track: models.Track{
				Name:   "π",
				Album:  "Aerial",
				Artist: []models.Artist{{Name: "Kate Bush"}},
			},
			wantRecordingMBID: "c1983e4d-cc94-4f11-9716-8fc7851494cc",
			wantAlbumContains: "Aerial",
		},
		{
			name: "alt-J Breezeblocks",
			track: models.Track{
				Name:   "Breezeblocks",
				Album:  "An Awesome Wave",
				Artist: []models.Artist{{Name: "∆"}},
			},
			wantRecordingMBID:  "c8bd5cc0-763e-4117-a3f7-bcaf98658b39",
			wantArtistContains: "alt-J",
			wantAlbumContains:  "An Awesome Wave",
		},
		{
			name: "Sunn O))) My Wall",
			track: models.Track{
				Name:   "My Wall",
				Album:  "White1",
				Artist: []models.Artist{{Name: "Sunn O)))"}},
			},
			wantArtistContains: "Sunn O)))",
			wantAlbumContains:  "White1",
			wantMinDurationMs:  1200000,
		},
		{
			name: "Justice D.A.N.C.E.",
			track: models.Track{
				Name:   "D.A.N.C.E.",
				Album:  "†",
				Artist: []models.Artist{{Name: "Justice"}},
			},
			wantRecordingMBID: "d18a1284-d6a1-42d9-b0c1-b247e9f27b80",
			wantAlbumContains: "Justice",
		},
		{
			name: "Silk Sonic Leave The Door Open",
			track: models.Track{
				Name:   "Leave The Door Open",
				Album:  "An Evening With Silk Sonic",
				Artist: []models.Artist{{Name: "Bruno Mars, Anderson .Paak"}},
			},
			wantRecordingMBID:  "baded4c1-1bda-4891-bee8-2074383b6c2e",
			wantArtistContains: "Silk Sonic",
		},
		{
			name: "KIDS SEE GHOSTS Reborn",
			track: models.Track{
				Name:   "Reborn",
				Album:  "KIDS SEE GHOSTS",
				Artist: []models.Artist{{Name: "Kanye West, Kid Cudi"}},
			},
			wantRecordingMBID:  "02f5cf43-a902-4b1f-b2d8-92d8550937ac",
			wantArtistContains: "KIDS SEE GHOSTS",
		},
		{
			name: "Jack U Where Are U Now",
			track: models.Track{
				Name:   "Where Are Ü Now",
				Album:  "Skrillex and Diplo Present Jack Ü",
				Artist: []models.Artist{{Name: "Skrillex, Diplo"}},
			},
			wantRecordingMBID:   "c08b0227-b1c5-4426-af53-67baa1732894",
			wantISRC:            "USAT21500555",
			wantArtistContains:  "Jack Ü",
			wantAlbumContains:   "Jack Ü",
			forbidAlbumContains: "Floorfillers",
		},
		{
			name: "Get Lucky",
			track: models.Track{
				Name:   "Get Lucky (feat. Pharrell Williams and Nile Rodgers)",
				Album:  "Random Access Memories",
				Artist: []models.Artist{{Name: "Daft Punk"}},
			},
			wantRecordingMBID: "833f00e1-781f-4edd-90e4-e52712618862",
			wantISRC:          "USQX91300108",
			wantAlbumContains: "Random Access Memories",
		},
		{
			name: "LiSA Gurenge",
			track: models.Track{
				Name:   "Gurenge",
				Album:  "LEO-NiNE",
				Artist: []models.Artist{{Name: "LiSA"}},
			},
			wantRecordingMBID: "91b99374-9fe6-4183-b306-8d95fbcf0b9f",
			wantAlbumContains: "LEO-NiNE",
		},
		{
			name: "Tamally Maak",
			track: models.Track{
				Name:   "Tamally Maak",
				Album:  "Tamally Maak",
				Artist: []models.Artist{{Name: "Amr Diab"}},
			},
			wantAlbumContains: "Amr Diab",
			wantISRC:          "EGA020501614",
			wantMinDurationMs: 200000,
		},
		{
			name: "Adele Someone Like You",
			track: models.Track{
				Name:   "Someone Like You",
				Album:  "21",
				Artist: []models.Artist{{Name: "Adele"}},
			},
			wantRecordingMBID: "028efe7f-cdfb-4135-846f-848f2fff15b1",
			wantAlbumContains: "21",
		},
		{
			name: "Weezer Buddy Holly",
			track: models.Track{
				Name:   "Buddy Holly",
				Album:  "Weezer (Blue Album)",
				Artist: []models.Artist{{Name: "Weezer"}},
			},
			wantRecordingMBID: "d615590b-1546-441d-9703-b3cf88487cbd",
			wantAlbumContains: "Weezer",
		},
		{
			name: "Beyonce Partition",
			track: models.Track{
				Name:   "Partition",
				Album:  "BEYONCÉ",
				Artist: []models.Artist{{Name: "Beyoncé"}},
			},
			wantRecordingMBID: "db5082ae-a55d-4b91-9e22-130101a5becb",
			wantAlbumContains: "BEYONCÉ",
		},
		{
			name: "Bohemian Rhapsody Remastered",
			track: models.Track{
				Name:   "Bohemian Rhapsody - Remastered 2011",
				Album:  "A Night at the Opera (2011 Remaster)",
				Artist: []models.Artist{{Name: "Queen"}},
			},
			wantRecordingMBID: "b1a9c0e9-d987-4042-ae91-78d6a3267d69",
			wantAlbumContains: "A Night at the Opera",
		},
		{
			name: "One-Winged Angel",
			track: models.Track{
				Name:   "One-Winged Angel",
				Album:  "FINAL FANTASY VII Original Soundtrack",
				Artist: []models.Artist{{Name: "Nobuo Uematsu"}},
			},
			wantRecordingMBID:  "e209d2ae-3d61-4a91-9c6b-7275b22d84a0",
			wantArtistContains: "植松伸夫",
			wantAlbumContains:  "Original Soundtrack",
		},
		{
			name: "911 / Mr. Lonely",
			track: models.Track{
				Name:   "911 / Mr. Lonely",
				Album:  "Flower Boy",
				Artist: []models.Artist{{Name: "Tyler, The Creator"}},
			},
			wantRecordingMBID: "052d311c-c9f5-4e55-b1cb-83e7d058520a",
			wantAlbumContains: "Flower Boy",
		},
		{
			name: "Pink + White",
			track: models.Track{
				Name:   "Pink + White",
				Album:  "Blonde",
				Artist: []models.Artist{{Name: "Frank Ocean"}},
			},
			wantRecordingMBID: "d90934be-302a-4e0d-a1dd-b94df3421f33",
			wantAlbumContains: "Blonde",
		},
		{
			name: "(Nice Dream)",
			track: models.Track{
				Name:   "(Nice Dream)",
				Album:  "The Bends",
				Artist: []models.Artist{{Name: "Radiohead"}},
			},
			wantRecordingMBID: "b271dd19-ecee-4f87-b98a-a26b724f00e9",
			wantAlbumContains: "The Bends",
		},
		{
			name: "...Baby One More Time",
			track: models.Track{
				Name:   "...Baby One More Time",
				Album:  "...Baby One More Time",
				Artist: []models.Artist{{Name: "Britney Spears"}},
			},
			wantRecordingMBID: "652e6d59-2e08-440a-ad57-2a5da3fc4607",
			wantAlbumContains: "Baby One More Time",
		},
		{
			name: "19-2000 (Soulchild Remix)",
			track: models.Track{
				Name:   "19-2000 (Soulchild Remix)",
				Album:  "Gorillaz",
				Artist: []models.Artist{{Name: "Gorillaz"}},
			},
			wantRecordingMBID: "44f962fb-bb65-445e-8733-e926bcca9677",
			wantAlbumContains: "Gorillaz",
		},
		{
			name: "Windowlicker",
			track: models.Track{
				Name:   "Windowlicker",
				Album:  "Windowlicker",
				Artist: []models.Artist{{Name: "Aphex Twin"}},
			},
			wantRecordingMBID: "6e2ca4ec-eda1-4ce4-8d65-1d9366ba8079",
			wantAlbumContains: "Windowlicker",
		},
		{
			name: "A Cruel Angel's Thesis",
			track: models.Track{
				Name:   "A Cruel Angel's Thesis",
				Artist: []models.Artist{{Name: "Yoko Takahashi"}},
			},
			wantRecordingMBID:   "99b455ec-7f1e-49b2-bcbc-b8ee3302dbb1",
			wantArtistContains:  "高橋洋子",
			forbidAlbumContains: "SHIT",
			wantMinDurationMs:   200000,
		},
		{
			name: "Smashing Pumpkins 1979",
			track: models.Track{
				Name:   "1979",
				Album:  "Mellon Collie and the Infinite Sadness",
				Artist: []models.Artist{{Name: "Smashing Pumpkins"}},
			},
			wantRecordingMBID: "b4486e7a-2688-4b1d-a1fb-32244a6ab902",
			wantAlbumContains: "Mellon Collie",
		},
		{
			name: "B.Y.O.B.",
			track: models.Track{
				Name:   "B.Y.O.B.",
				Album:  "Mezmerize",
				Artist: []models.Artist{{Name: "System of a Down"}},
			},
			wantRecordingMBID: "70f8b96e-4c77-412a-84ca-fd5b12ebcca8",
			wantAlbumContains: "Mezmerize",
		},
		{
			name: "M.A.A.D City",
			track: models.Track{
				Name:   "M.A.A.D City",
				Album:  "good kid, m.A.A.d city",
				Artist: []models.Artist{{Name: "Kendrick Lamar"}},
			},
			wantRecordingMBID: "a088cea0-8b83-469e-ae71-3a048fd87216",
			wantAlbumContains: "good kid, m.A.A.d city",
		},
		{
			name: "Rihanna S&M",
			track: models.Track{
				Name:   "S&M",
				Album:  "Loud",
				Artist: []models.Artist{{Name: "Rihanna"}},
			},
			wantRecordingMBID: "cff37bad-138a-43ae-adce-776829a031f5",
			wantAlbumContains: "Loud",
		},
		{
			name: "Cee Lo Green Fuck You",
			track: models.Track{
				Name:   "Fuck You",
				Album:  "The Lady Killer",
				Artist: []models.Artist{{Name: "Cee Lo Green"}},
			},
			wantRecordingMBID: "bc99ae9e-4111-457d-8a32-78452d2e7623",
			wantAlbumContains: "The Lady Killer",
		},
		{
			name: "DDU-DU DDU-DU",
			track: models.Track{
				Name:   "DDU-DU DDU-DU",
				Album:  "SQUARE UP",
				Artist: []models.Artist{{Name: "BLACKPINK"}},
			},
			wantRecordingMBID: "1c3e8c57-c9d6-4470-ae9b-18985765b56d",
			wantAlbumContains: "SQUARE UP",
		},
		{
			name: "Ca plane pour moi",
			track: models.Track{
				Name:   "Ça plane pour moi",
				Artist: []models.Artist{{Name: "Plastic Bertrand"}},
			},
			wantRecordingMBID: "e1299622-8676-405a-9d0a-4ae7f2528e2f",
		},
		{
			name: "99 Luftballons",
			track: models.Track{
				Name:   "99 Luftballons",
				Album:  "Nena",
				Artist: []models.Artist{{Name: "Nena"}},
			},
			wantRecordingMBID: "f4655387-c676-4b07-9a27-f560ba254170",
			wantAlbumContains: "Nena",
		},
		{
			name: "Sultans of Swing (Live)",
			track: models.Track{
				Name:   "Sultans of Swing (Live)",
				Album:  "Alchemy: Dire Straits Live",
				Artist: []models.Artist{{Name: "Dire Straits"}},
			},
			wantRecordingMBID: "442b04f2-9504-49e5-ab8a-578ed7c841fb",
			wantAlbumContains: "Alchemy",
			wantMinDurationMs: 600000,
		},
		{
			name: "World Is Mine",
			track: models.Track{
				Name:   "World Is Mine",
				Artist: []models.Artist{{Name: "supercell"}},
			},
			wantRecordingMBID:   "b5c3432e-7ec5-4d81-92fe-e8e8e8dbd18b",
			wantArtistContains:  "supercell",
			forbidAlbumContains: "Remix",
			wantISRC:            "JPP400900066",
		},
		{
			name: "Don't You (Forget About Me)",
			track: models.Track{
				Name:   "Don't You (Forget About Me)",
				Album:  "The Breakfast Club",
				Artist: []models.Artist{{Name: "Simple Minds"}},
			},
			wantRecordingMBID: "97dacaa4-a9e9-4892-b7dd-91d87f93bce0",
			wantAlbumContains: "The Breakfast Club",
		},
		{
			name: "I'm Not Okay (I Promise)",
			track: models.Track{
				Name:   "I'm Not Okay (I Promise)",
				Album:  "Three Cheers for Sweet Revenge",
				Artist: []models.Artist{{Name: "My Chemical Romance"}},
			},
			wantRecordingMBID: "cfd041f1-a94f-4365-aef4-35bb248b86dc",
			wantAlbumContains: "Three Cheers",
		},
		{
			name: "Cosmos People Bilingual",
			track: models.Track{
				Name:           "Dear You",
				Album:          "Dear You",
				ServiceBaseUrl: "https://music.youtube.com",
				Artist:         []models.Artist{{Name: "宇宙人 Cosmos People"}},
			},
			wantRecordingMBID:  "2297d4d2-ac45-4450-bdc9-949ac4452603",
			wantArtistContains: "宇宙人",
			wantISRC:           "TWK232616207",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hydrateWithTransientRetry(mb, tc.track)
			if err != nil {
				t.Fatalf("HydrateTrack(%q) failed: %v", tc.name, err)
			}
			if tc.wantRecordingMBID != "" {
				gotMBID := "<nil>"
				if got.RecordingMBID != nil {
					gotMBID = *got.RecordingMBID
				}
				if gotMBID != tc.wantRecordingMBID {
					t.Errorf("RecordingMBID = %s, want %s (album=%q)", gotMBID, tc.wantRecordingMBID, got.Album)
				}
			}
			if tc.wantArtistContains != "" {
				matched := false
				for _, a := range got.Artist {
					if strings.Contains(a.Name, tc.wantArtistContains) {
						matched = true
						break
					}
				}
				if !matched {
					t.Errorf("Artist = %+v, want substring %q", got.Artist, tc.wantArtistContains)
				}
			}
			if tc.wantAlbumContains != "" && !strings.Contains(strings.ToLower(got.Album), strings.ToLower(tc.wantAlbumContains)) {
				t.Errorf("Album = %q, want substring %q", got.Album, tc.wantAlbumContains)
			}
			if tc.forbidAlbumContains != "" && strings.Contains(strings.ToLower(got.Album), strings.ToLower(tc.forbidAlbumContains)) {
				t.Errorf("Album = %q must not contain %q", got.Album, tc.forbidAlbumContains)
			}
			if tc.wantISRC != "" && got.ISRC != tc.wantISRC {
				t.Errorf("ISRC = %q, want %q", got.ISRC, tc.wantISRC)
			}
			if tc.wantMinDurationMs > 0 && got.DurationMs < tc.wantMinDurationMs {
				t.Errorf("DurationMs = %d, want >= %d", got.DurationMs, tc.wantMinDurationMs)
			}
		})
	}
}
