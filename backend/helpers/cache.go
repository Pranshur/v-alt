package helpers

// Cap empties a cache that has reached max entries before one more is added, so a V-alt that runs for months doesn't
// grow with every file it has ever looked at (the Pi has 1 GB). What's still wanted is worked out again.
func Cap[K comparable, V any](cache map[K]V, max int) {
	if len(cache) >= max {
		clear(cache)
	}
}
