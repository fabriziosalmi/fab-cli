package search

import "regexp"

// What a person is after is often in the words that say nothing about the
// subject: "ssh does not work" is not a question about ssh, and "open port 8080"
// does not ask which ports are open. The ranking drops those words, so the
// intent is read here from the question as it was typed.

var troubleRe = regexp.MustCompile(`(?i)\b(non ?(funziona\w*|va|vanno|parte|partono|risponde|risolve|gira|riesc\w+|compare|si (avvia|apre|accende|connette|collega|vede))|` +
	`continua a|si (riavvia|blocca|impalla|spegne|pianta)|(does|do|is|are|did|was|has|can|will)(n'?t| not)|cannot|won'?t|` +
	`down|broken|fail(s|ed|ing)?|stuck|keeps|crash\w*|refused|denied|timeout|rott[oa]|error[ei]?s?|problem\w*|issues?|` +
	`tropp[oa]|too (much|many|slow)|lent[oa]|slow|pien[oa]|full)\b`)

// ReportsTrouble reports whether the person has something that does not work,
// and not a subject to read about or a thing to do.
func ReportsTrouble(question string) bool {
	return troubleRe.MatchString(ignoranceRe.ReplaceAllString(question, ""))
}

// "i don't know what a vlan is" is a question, not a fault.
var ignoranceRe = regexp.MustCompile(`(?i)\b(don'?t|do not|didn'?t) (know|understand|get|remember)\b`)

var aboutTroubleRe = regexp.MustCompile(`(?i)\b(non (si |parte|gira|funzion|risol|rispond|blocca|fa |va |raggiung|riesc|compare|aggiorna)|err(or\w*|_\w+)|\d{3}\b|fallisc\w+|fallit\w+|fail(s|ed|ing|ure)?\b|debug\w*|problem\w*|lent[oa]\b|pien[oa]\b|scadut[oa]\b|` +
	`refused|denied|crash\w*|oom\b|down\b|triage|diagnos\w+|troubleshoot\w*|tropp[oa]\b|appes[oa]\b|occupa\w*|busy|already|sbagliat\w+|conflict\w*|slow\b|stuck|no space|full\b)`)

// AboutTrouble reports whether a title is about something that does not work.
func AboutTrouble(title string) bool { return aboutTroubleRe.MatchString(title) }

var changeRe = regexp.MustCompile(`(?i)(?:^|[,;:.!?]\s)\W*(how (do i|to|can i) |i (want|need) to |come ?(si ?)?|voglio |vorrei |devo )?(` +
	`open|close|block|allow|expose|restart|reboot|remove|delete|add|install|enable|disable|create|expand|resize|register|renew|revoke|change|train|merge|approve|kill|stop|rename|split|undo|revert|encrypt|rotate|sign|convert|update|upgrade|mount|` +
	`aprire|apr[oie]|chiud(ere|[oie])|blocc(are|[oa])|permettere|permett[oi]|riavvi(are|[oa])|rimuov(ere|[oie])|togli(ere|amo)?|tolgo|cancell(are|[oa])|elimin(are|[oa])|` +
	`aggiung(ere|[oie])|install(are|[oa])|abilit(are|[oa])|disabilit(are|[oa])|cre(are|[oa])|allarg(are|[oa])|registr(are|a)|rinnov(are|[oa])|revoc(are|[oa])|cambi(are|[oa])|addestr(are|[oa])|approv(are|[oa])|uccid(ere|[oi])|ferm(are|[oa])|rinomin(are|[oa])|divid(ere|[oi])|annull(are|[oa])|cifr(are|[oa])|ruot(are|[oa])|firm(are|[oa])|convert(ire|[oi])|aggiorn(are|[oa])|mont(are|[oa]))\b`)

var lookRe = regexp.MustCompile(`(?i)^\W*(find|show|list|search|which|how (much|many)|trov(are|[aoi])|mostra(re|mi)?|cerc(are|[ao])|elenc(are|[ao])|vedere|quant[oaie]|quali)\b`)

// AsksLook reports whether the person only wants to see something: a command
// that writes a file is not what they asked for.
func AsksLook(question string) bool { return lookRe.MatchString(question) }

// "open ports" and "open files" are things to look at.
var openThingsRe = regexp.MustCompile(`(?i)^\W*open (ports|files|sockets|connections)\b`)

// AsksChange reports whether the person wants to change something: a command
// that only looks is not what they asked for.
func AsksChange(question string) bool {
	return changeRe.MatchString(question) && !openThingsRe.MatchString(question)
}
