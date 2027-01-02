package pii

var (
	tokBearer = []byte("bearer")
	tokSecret = []byte("secret")
	tokEmail  = []byte("email")
	tokCard   = []byte("card")
	tokSSN    = []byte("ssn")
)

// ScanTokens visits each detected PII span in in (email, card, ssn, bearer, sk)
// in source order. Copy any bytes retained beyond the callback.
func ScanTokens(in []byte, fn func(kind, masked []byte, offset int64) error) error {
	var tokLast4 [4]byte
	i := 0
	for i < len(in) {
		b := in[i]
		if b >= 0x80 {
			i++
			continue
		}
		if b == 'B' || b == 'b' {
			if end, ok := matchBearer(in, i); ok {
				if err := fn(tokBearer, redactedBearer, int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if b == 's' {
			if end, ok := matchSK(in, i); ok {
				if err := fn(tokSecret, redactedSK, int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if isLocalChar(b) && b != '.' {
			if at, end, ok := matchEmail(in, i); ok {
				if err := fn(tokEmail, in[at+1:end], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		if isDigit(b) {
			if end, _, ok := matchCard(in, i); ok {
				n := 0
				for k := end - 1; k >= i && n < 4; k-- {
					if isDigit(in[k]) {
						tokLast4[3-n] = in[k]
						n++
					}
				}
				if err := fn(tokCard, tokLast4[4-n:], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
			if end, ok := matchSSN(in, i); ok {
				if err := fn(tokSSN, in[i+7:end], int64(i)); err != nil {
					return err
				}
				i = end
				continue
			}
		}
		i++
	}
	return nil
}
