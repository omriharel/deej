//go:build headless

package deej

const headlessBuild = true

func (d *Deej) initializeTray(run func() error) error { return run() }
