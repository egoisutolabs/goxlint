package ssa

func audit() {}
func work()  {}

func HandlerOK() {
	audit()
	work()
}

func HandlerBad() { // want "HandlerBad misses audit"
	work()
}
