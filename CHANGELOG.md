# Changelog

Semantic versioning; below v1.0.0 a new API or a breaking change raises the
minor version. Releases before v0.5.0 are described by their git history.

## v0.5.1

### Fixed

- A sized reader over a bare `io.ByteReader` held up to some hundreds of KiB
  more than `ReaderFootprint` said: its bit-serial decoder had buffers of its
  own. It now works in the reader's output buffer.
- The bit-serial decoder reported bits that name no codeword (the two unused
  codes of the fixed distance code, for one) as `io.ErrUnexpectedEOF` when the
  input ended there. It is now `ErrHuffman`, as with the table decoder.
- A dynamic block whose two codes are both invalid could be reported with a
  different sentinel by the two decoders; both now name the distance code.

## v0.5.0

### Added

- `NewReaderSize(r, outChunk)` and `zlib.NewReaderSize(r, outChunk)`: a
  streaming reader with a smaller fixed footprint, its buffers its own and kept
  by `Reset`. `DefaultOutChunk` and `MinOutChunk` bound the chunk.
- `ReaderFootprint(outChunk)` and `zlib.ReaderFootprint(outChunk)`: the heap
  such a reader holds.
- `ErrCorrupt`: every error reporting a malformed stream matches it with
  `errors.Is`, the zlib header and checksum errors included.

The sentinel errors keep their names and messages.

### Fixed

- A stream cut short could be reported as `ErrDistance` or `ErrHuffman`: the
  error was decided from the zeros the decoder reads past the end of its input.
  It is now `io.ErrUnexpectedEOF`, and the same block decodes the same way
  however the source cuts it into pieces.
- A stream cut short could deliver up to a few dozen bytes made of those zeros
  before the error. Everything delivered now comes from the input.
