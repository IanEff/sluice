package gate

func Decide(floor FloorResult, kept []Finding) Verdict {
	if !floor.Green {
		return Verdict{Pass: false, Reason: "floor red"}
	}
	for _, f := range kept {
		if f.Blocking {
			return Verdict{Pass: false, Reason: "blocking finding"}
		}
	}
	return Verdict{Pass: true}
}

type Verdict struct {
	Pass   bool
	Reason string
}

type FloorResult struct {
	Green bool
}

type Finding struct {
	Blocking bool
}
