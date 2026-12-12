# Silo MusicBrainz Metadata

A [Silo](https://github.com/Silo-Server/silo-server) metadata plugin for music libraries. It matches each album to a [MusicBrainz](https://musicbrainz.org) release group and fills in the title, release year, genres and credited artists, with a cover from the [Cover Art Archive](https://coverartarchive.org) and, optionally, a description, record label and artist fan art from [TheAudioDB](https://www.theaudiodb.com).

It needs a Silo build with the **Music** library type, which gives music libraries their own **Music** metadata level. Audiobook sources such as Audible never run on albums, and this plugin never runs on audiobooks.

## Folder layout

One folder per album, with tagged audio files:

```
Music/
  Simon & Garfunkel - Bridge over Troubled Water (1970)/
    01 - Bridge over Troubled Water.flac
    02 - El Condor Pasa.flac
```

The folder name does not matter. Silo reads the album title from the `album` tag and the album artist from `album_artist` (or `artist`), and the plugin searches MusicBrainz for both together. Edition notes such as `(Deluxe Edition)` or `[Remastered]` are ignored when comparing titles.

## Matching

- **Automatic.** Silo matches new albums in the background. A match needs the title to agree and, when the album has an artist tag, one of MusicBrainz's credited artists to agree with it. Among equal matches the plugin prefers the album released in the tagged year, then studio albums over compilations and live records.
- **By hand.** Paste a MusicBrainz link or ID into the Match dialog. A release group (`musicbrainz.org/release-group/…`) or a release (`musicbrainz.org/release/…`, the ID MusicBrainz Picard writes as `MUSICBRAINZ_ALBUMID`) both work.
- **Covers.** An album's own cover (a `cover.jpg` or embedded art) always wins. The Cover Art Archive cover only fills a missing one.
- **Speed.** MusicBrainz allows one request a second, so the plugin waits between requests. A large library takes a while to match the first time. When MusicBrainz says to slow down, Silo pauses the plugin for a minute instead of failing albums.

## Settings

| Setting | Default | What it does |
|---|---|---|
| TheAudioDB | On | Adds album descriptions, record labels and the artist's fan art as the album backdrop. |
| TheAudioDB key | Free key (`123`) | Your own TheAudioDB key, if you have one. The plugin uses only the free v1 API. |

## Building

```bash
make build
```

```bash
make test
```

Releases are built by the **Release** workflow: run it from the Actions tab with a version such as `1.0.0`, or push a `v*` tag.

## License

AGPL-3.0-or-later. Album data comes from MusicBrainz (CC0) and the Cover Art Archive; descriptions and fan art come from TheAudioDB under its own terms.
