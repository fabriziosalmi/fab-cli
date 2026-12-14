package search

import (
	"strings"
	"unicode"
)

var folder = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ä", "a", "è", "e", "é", "e", "ê", "e", "ë", "e",
	"ì", "i", "í", "i", "î", "i", "ï", "i", "ò", "o", "ó", "o", "ô", "o", "ö", "o",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ç", "c", "ñ", "n",
)

// Words splits text into lowercase words without accents.
func Words(s string) []string {
	return strings.FieldsFunc(folder.Replace(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// stopwords carry no subject: articles, pronouns, auxiliaries and the words
// people put around a question, in Italian and in English.
var stopwords = func() map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(`
a ad ai al alla alle allo agli all an anche ancora avere aveva avevo che chi ci cio ciao come con col cosa cose cos cui
da dal dalla dalle dallo dagli dai dall davvero de degli dei del della delle dello dell dentro deve devi devo di dice dici dire dimmi dove dopo dovrei due
e ed era erano esiste essere fa faccio fai fanno far fare fatto fra fin fino funziona funzionano funzionare funzionava funzioni gia gli ha hai hanno ho i il in invece io la le lei lo loro lui l
ma me mentre metti mettere mettiamo mi mia mie miei mio molto ne nei nel nella nelle nello negli nell niente no noi non nostro nulla o ogni oppure ora per perche pero piu po poco poi posso possiamo possibile potrei prima problema problemi proprio puo puoi
qual quale quali qualche qualcosa qualcuno quando quanta quante quanti quanto quella quelle quelli quello quel questa queste questi questo quest qui riesco riesce andato andata andati andate bene conosco conosci partendo tre
sa sai sapere se sei sempre senza serve servono si sia siamo sono sta stai stanno sto solo sopra sotto sua sue sugli sui sul sulla sulle sullo suo suoi
te ti tipo tra troppo tu tua tue tuo tutta tutte tutti tutto un una uno usando usano usato va vado vanno vi voglio volta volte vorrei vuole c d un quant dov com e
oggi adesso dammi spiegami spiega aiuto aiutami grazie ok meglio conviene consigli consiglio bisogna basta continua modo fare
about after all am and any are as at be because been best better before but by can cannot cant could d did do does doesn doing don dont down each else ever every few for from
get gets getting give go going good got had has have having help here how i if im in into is isn it its just keep keeps know let like ll m make making many may me mean means more most much must my
need needs never no not now of off on one only or other our out over own please possible problem problems put re really s same set should show so some someone still such
t tell today right currently than that the their them then there these they thing two three inside things this those through to too try trying under until up us use used uses using ve very vs want was way we well were what whats when where which while who why will with within without won work working works would yes you your
`) {
		m[w] = true
	}
	return m
}()

// Filler reports whether a word says nothing about the subject of a question.
func Filler(word string) bool { return stopwords[strings.ToLower(word)] }

// suffixes is ordered: the first one that leaves a long enough root wins.
var suffixes = []string{
	"izzazion", "azion", "izion", "uzion", "ament", "iment", "izzar", "izzat", "isc",
	"and", "end", "at", "it", "ut", "ar", "er", "ir", "or", "ing", "ed", "h", "i",
}

// Stem reduces an Italian word, or an English plural, to a root that its
// inflections share: aggiornare, aggiorno and aggiornamenti give "aggiorn".
// It is deliberately small: the same function runs on queries and documents,
// so what matters is that inflections meet, not that the root is a word.
func Stem(w string) string {
	if len(w) < 4 || strings.ContainsAny(w, "0123456789") {
		return w
	}
	if strings.HasSuffix(w, "ies") && len(w) > 5 {
		w = w[:len(w)-3] + "y"
	} else if strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is") {
		w = w[:len(w)-1]
		if len(w) < 4 { // "pdfs" and "logs" meet "pdf" and "log", that are too short to be cut
			return w
		}
	}
	if strings.ContainsRune("aeio", rune(w[len(w)-1])) {
		w = w[:len(w)-1]
	}
	if w == "processor" { // not a process
		return w
	}
	for _, s := range suffixes {
		if strings.HasSuffix(w, s) && len(w)-len(s) >= 4 {
			return w[:len(w)-len(s)]
		}
	}
	return w
}
