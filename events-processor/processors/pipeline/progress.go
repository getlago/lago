package pipeline

// Step is a side effect of processing a record: a message produced or a flag set.
type Step uint8

const (
	StepEnriched Step = 1 << iota
	StepChargedInAdvance
	StepFlagged
)

// Progress records the steps a record already went through, so that processing
// it again after a failure only runs the steps that are still missing.
// A record is processed by one goroutine at a time, so it needs no lock.
type Progress struct {
	done     Step
	enriched any
}

// Enriched returns the enriched event kept once it was produced. A later round sends the next
// steps from it, as enriching the record again could give another result.
func (p *Progress) Enriched() any {
	return p.enriched
}

func (p *Progress) KeepEnriched(event any) {
	p.enriched = event
}

func (p *Progress) Done(step Step) bool {
	return p.done&step != 0
}

func (p *Progress) Mark(step Step) {
	p.done |= step
}

// Run runs fn unless step is already done, and marks it done when fn succeeds.
func (p *Progress) Run(step Step, fn func() error) error {
	if p.Done(step) {
		return nil
	}

	if err := fn(); err != nil {
		return err
	}

	p.Mark(step)
	return nil
}
