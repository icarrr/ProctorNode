package platform

// WebPolicy makes the machine's browsers block websites during an exam, using
// their own admin policies. Set replaces the previous filters (Chrome's URL
// blocklist format); empty lists remove them. Filters outlive the agent
// process, so whoever sets them must also clear them. changed is true when the
// stored filters differ from before, even if part of the write failed.
type WebPolicy interface {
	Set(block, allow []string) (changed bool, err error)
}

// SystemWebPolicy is the implementation for this OS (a no-op outside Windows).
func SystemWebPolicy() WebPolicy { return systemWebPolicy }
