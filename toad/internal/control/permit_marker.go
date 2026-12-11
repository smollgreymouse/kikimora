package control

import "slices"

// permitMarker returns the copy of the committed marker a reload permit
// carries. The zone list is cloned so a later append to the copy cannot
// reach the committed marker, and the clone keeps its shape: the marker of
// an install whose last managed role was retired reads back as an empty,
// non-nil list, and the permit is compared with the exact sameManagedMarker.
// A nil clone of that list never compared equal, so the startup retirement
// proof refused on every start.
func permitMarker(marker managedModeMarker) managedModeMarker {
	copied := marker
	copied.ManagedZones = slices.Clone(marker.ManagedZones)
	return copied
}
