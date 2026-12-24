# Changelog

Semantic versioning; below v1.0.0 a new API or a breaking change raises the
minor version. Releases before v0.5.0 are described by their git history.

## v0.5.0

### Added

- `NewReaderSize(r, outChunk)` and `zlib.NewReaderSize(r, outChunk)`: a
  streaming reader with a smaller fixed footprint, its buffers its own and kept
  by `Reset`. `DefaultOutChunk` and `MinOutChunk` bound the chunk.
- `ReaderFootprint(outChunk)` and `zlib.ReaderFootprint(outChunk)`: the heap
  such a reader holds.
- `ErrCorrupt`: every error reporting a malformed stream matches it with
  `errors.Is`, the zlib header and checksum errors included.

The sentinel errors keep their names and messages; `NewReader` is unchanged.
