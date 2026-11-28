#include "core/CoreBackend.h"

// 09G-W3.9: CoreBackend is header-only now. describeTunnelImport (the
// desktop-side import classifier) is gone — the Go core is the only
// protocol import authority, and the UI transports raw share text verbatim.
// The TU stays because every test target lists it as a source.
