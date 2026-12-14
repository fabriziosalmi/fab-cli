package recipes

import (
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/search"
)

// sameWords are the words people use for one thing, in Italian and in English.
// A line is a group: each word stands for the others. In "a > b c" only a stands
// for b and c: a png is an image, an image is not a png. Inflections are not
// needed, search.Stem joins them. A word with two meanings, such as "word" (the
// program) or "scan" (of a paper), belongs to no group.
const sameWords = `
unire unisci merge join combine concatenate concatena accorpare fondere attaccare append insieme together
comprimere riduci rimpicciolire ridimensiona compress shrink reduce resize scale downscale alleggerire smaller piccolo dimagrire
pesante peso pesa grande big large heavy huge size dimensione
archiviare archivio archive pack impacchettare zip zippare tar tarball bundle
convertire converti convert trasforma transform turn esportare export render passare change cambia formato format
creare crea create generare generate costruire
estrarre estrai extract ricavare rip dump tirare fuori prendi pull
mostrare mostra list elencare elenco vedere vedi view display visualizzare
controllare controlla check verificare verifica validate validare lint inspect ispezionare analizzare analyze analyse audit esaminare examine
scansionare > controllare check
scan > controllare check
cercare cerca search find trovare trova look locate localizzare rintracciare
scaricare scarica download fetch recuperare salvare save grab retrieve
togliere togli rimuovere rimuovi remove cancellare delete strip eliminare erase pulire clean wipe
copiare copia copy trasferire transfer upload send mandare inviare spostare move caricare push
foto fotografia immagine image photo picture pic
png > immagine
jpg jpeg
jpg > immagine
jpeg > immagine
heic > foto
webp > immagine
screenshot > immagine
video filmato movie film clip footage
mp4 > video
mov > video
mkv > video
audio suono sonoro sound mp3 traccia track soundtrack
cartella directory folder dir
testo text frase phrase stringa string parola
funzione > riga line testo
function > line riga text
pagina page facciata
dipendenza dependency libreria library pacchetto package
lockfile > dipendenze dependencies
vulnerabile vulnerability vulnerabilita cve cves falla buco bucato hole bug
segreto secret password credenziale credential token
errore error mistake sbaglio bug
mail email posta mailbox inbox gmail
nota note appunto
decisione decision deciso decided decidere
ricordare ricordami > memoria decisioni
recall > memory decisions
remember > memory decisions
aggiornare aggiornamento update upgrade outdated vecchio newer
programma program app applicazione application tool strumento software
visita visit visitatore visitor traffico traffic
raggiungibile reachable spento vivo alive rispondere respond online
aperto open
esporre espone expose
occupare occupa fill taking riempire
mangiare eat eating consumare consume mangiano consumano
mangiare mangiano mangia eating > occupa
certificato certificate cert crt
scadere scade expire expiry scadenza expiration
leggibile readable pretty beautify formattare indentare
valido valid
sintassi syntax
tabella table
esecuzione running girare girando attivo active acceso
pr prs
pr > pull request
prs > pull request
mr mrs
mr > merge request
mrs > merge request
aspettare waiting sospeso pending aperto open revisionare review
pipeline workflow build action
passare pass verde green riuscire success rosso red fallire failed
segnalazione issue ticket
progetto project repository repo
codice code codebase sorgente source
hash checksum sha256 impronta fingerprint digest integro integrita integrity
metadati metadata exif
dati data > metadati
cambia change > ridimensiona
posizione position location gps luogo
durare dura durata duration long lungo length
link url
ricercabile searchable
scansione scannerizzato scansionato scanned
riconoscere recognize ocr
markdown md
docx > word
script bash shell sh
storia history cronologia
introdurre introduce introdotto aggiungere add added
sparire scomparso disappear vanished > rimosso removed
riga line
contenere contain menzionare mention comparire compare appear
disco disk
spazio space
processore processor cpu
programmi programs apps > processo process
hogging > consuma usage
burning macinare macinando > cpu
box > host server
drive drives > disk
crashed crashato > failed
behind indietro > outdated
song canzone brano > track
todo todos > tasks
words > text
lapse runs > expire
taken > registered
gente people > visitors
enorme > grande
correct giusto giusta > corrisponde match
selectable selezionabile selezionare > searchable ricercabile
wrote author autore
output > log
sensible > create
swappando swapping > swap
attiva attivita task tasks
`

var lexicon = parseWords(sameWords)

func parseWords(groups string) search.Lexicon {
	out := make(search.Lexicon)
	for _, line := range strings.Split(strings.TrimSpace(groups), "\n") {
		from, to, oneWay := strings.Cut(line, ">")
		words := strings.Fields(from)
		if !oneWay {
			to = from
		}
		for _, w := range words {
			for _, alt := range strings.Fields(to) {
				if alt != w {
					out[w] = append(out[w], alt)
				}
			}
		}
	}
	return out
}
