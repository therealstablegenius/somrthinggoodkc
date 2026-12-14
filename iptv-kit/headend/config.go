package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type Rung struct {
	Name    string `json:"name"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Bitrate int    `json:"kbps"` // video kbps
}

type Item struct {
	Src       string  `json:"src"`       // file path or https URL
	Title     string  `json:"title"`
	Desc      string  `json:"desc,omitempty"`
	License   string  `json:"license"`   // required for anything not owned
	SourceURL string  `json:"sourceUrl,omitempty"`
	Dur       float64 `json:"dur,omitempty"` // seconds; probed if 0
}

type Slot struct {
	Days  string `json:"days"`  // "Mon-Fri", "Sat,Sun", "Daily"
	Start string `json:"start"` // "18:00" local
	End   string `json:"end"`
	Title string `json:"title"`
	Desc  string `json:"desc,omitempty"`
}

type Channel struct {
	ID       string `json:"id"`
	Number   int    `json:"number"`
	Name     string `json:"name"`
	Type     string `json:"type"` // live | loop
	Input    string `json:"input,omitempty"` // live: rtmp:// srt:// http(s)://
	Backup   string `json:"backup,omitempty"`
	Label    string `json:"label,omitempty"` // text for audio-only visual and slate
	Dir      string `json:"dir,omitempty"`   // loop: folder of master files (owned)
	Items    []Item `json:"items,omitempty"` // loop: explicit list
	License  string `json:"license"`         // "owned" or a license; items may override
	Schedule []Slot `json:"schedule,omitempty"`
	Logo     string `json:"logo,omitempty"`
	Epoch    string `json:"epoch,omitempty"` // loop alignment, RFC3339
}

type XMLTV struct {
	URL string            `json:"url"`
	Map map[string]string `json:"map"` // xmltv channel id -> our channel id
}

type Brand struct {
	Name   string `json:"name"`   // shown on slates
	Accent string `json:"accent"` // hex, e.g. 0xe0b24f
	BG     string `json:"bg"`     // hex canvas color
	Slate  string `json:"slateText"`
}

type Config struct {
	Brand       Brand     `json:"brand"`
	Listen      string    `json:"listen"`
	DataDir     string    `json:"dataDir"`
	Encoder     string    `json:"encoder"` // x264 | nvenc
	Canvas      [2]int    `json:"canvas"`  // playout canvas, e.g. [1920,1080]
	FPS         int       `json:"fps"`
	Ladder      []Rung    `json:"ladder"`
	AudioKbps   int       `json:"audioKbps"`
	SegmentSec  float64   `json:"segmentSec"`
	PartSec     float64   `json:"partSec"`
	GopSec      float64   `json:"gopSec"`
	LocalHours  float64   `json:"localHours"` // segments kept on disk
	DVRHours    float64   `json:"dvrHours"`   // catch-up window (archive)
	Bug         string    `json:"bug"`        // PNG overlaid on every channel
	Slate       string    `json:"slate"`      // PNG shown when a feed is down (optional)
	Font        string    `json:"font"`
	Timezone    string    `json:"timezone"`
	Channels    []Channel `json:"channels"`
	EPG         struct {
		XMLTV        []XMLTV `json:"xmltv"`
		RefreshHours float64 `json:"refreshHours"`
		TMDBKey      string  `json:"tmdbKey"`
	} `json:"epg"`
	Archive struct {
		Endpoint  string `json:"endpoint"` // https://<account>.r2.cloudflarestorage.com
		Bucket    string `json:"bucket"`
		Prefix    string `json:"prefix"`
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
		PublicBase string `json:"publicBase"` // edge path serving archived segments, e.g. /iptv/archive
	} `json:"archive"`
	Discover struct {
		Enabled    bool     `json:"enabled"`
		Topics     []string `json:"topics"`
		EveryHours float64  `json:"everyHours"`
		YouTubeKey string   `json:"youtubeKey"`
	} `json:"discover"`
	Captions struct {
		Languages []string `json:"languages"` // e.g. ["en","es"]; first is the spoken language
	} `json:"captions"`
	AIKey     string `json:"aiKey"`      // AI service -> headend
	ModerateURL string `json:"moderateUrl"` // AI service moderation endpoint for chat
	Redis     string `json:"redis"`    // redis://host:6379
	Upstash   struct{ URL, Token string } `json:"upstash"`
	Postgres  string `json:"postgres"`
	OriginKey string `json:"originKey"` // edge -> origin shared secret
	AdminKey  string `json:"adminKey"`
}

// env:NAME values are read from the environment so secrets stay out of the file.
func envv(s string) string {
	if strings.HasPrefix(s, "env:") {
		return os.Getenv(strings.TrimPrefix(s, "env:"))
	}
	return s
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{Listen: ":8080", DataDir: "/data", Encoder: "x264", Canvas: [2]int{1920, 1080}, FPS: 30,
		AudioKbps: 128, SegmentSec: 2, PartSec: 0.5, GopSec: 1, LocalHours: 6, DVRHours: 168, Timezone: "America/Chicago",
		Font: "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf",
		Brand: Brand{Name: "TV", Accent: "0xe0b24f", BG: "0x0b0b0d", Slate: "We'll be right back"}}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.EPG.TMDBKey = envv(c.EPG.TMDBKey)
	c.Archive.AccessKey, c.Archive.SecretKey = envv(c.Archive.AccessKey), envv(c.Archive.SecretKey)
	c.Archive.Endpoint = envv(c.Archive.Endpoint)
	c.Redis, c.Postgres = envv(c.Redis), envv(c.Postgres)
	c.Upstash.URL, c.Upstash.Token = envv(c.Upstash.URL), envv(c.Upstash.Token)
	c.OriginKey, c.AdminKey, c.AIKey = envv(c.OriginKey), envv(c.AdminKey), envv(c.AIKey)
	if len(c.Ladder) == 0 {
		c.Ladder = []Rung{{"1080p", 1920, 1080, 5000}, {"720p", 1280, 720, 2800}, {"480p", 854, 480, 1200}, {"360p", 640, 360, 700}}
	}
	seen := map[string]bool{}
	for i := range c.Channels {
		ch := &c.Channels[i]
		if ch.ID == "" || seen[ch.ID] {
			return nil, fmt.Errorf("channel %d needs a unique id", i)
		}
		seen[ch.ID] = true
		if ch.Type != "live" && ch.Type != "loop" {
			return nil, fmt.Errorf("%s: type must be live or loop", ch.ID)
		}
		// Rights gate: nothing goes on air without a stated license.
		if ch.License == "" {
			return nil, fmt.Errorf("%s: set \"license\" (\"owned\", or the license the media is under)", ch.ID)
		}
		for j, it := range ch.Items {
			if it.License == "" && ch.License != "owned" {
				return nil, fmt.Errorf("%s item %d (%s): every non-owned item needs a license", ch.ID, j, it.Title)
			}
			if it.License == "" {
				ch.Items[j].License = ch.License
			}
		}
	}
	return c, nil
}
