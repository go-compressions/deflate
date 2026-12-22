// Package zlibref decodes consecutive zlib streams with the C zlib: the
// reference the benchmarks of this module measure the zlib package against.
// Its code is built only with -tags zlibref and needs zlib's header and
// library (-lz); without the tag the package is empty. The whole loop over the
// streams runs in C, so the reference does not pay one cgo call per stream.
package zlibref
