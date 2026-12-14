
# A question is text: a final ? that matches no file is dropped, and apostrophes
# inside words are kept (fab cos'è un WAF?). Only for lines that start with "fab ".
_fab_question_line() {
  emulate -L zsh
  [[ $BUFFER == fab\ * && $BUFFER != *[\"\\\|\;\&\<\>\$\`]* ]] || return 0
  if [[ $BUFFER == *\'* ]]; then
    [[ ${BUFFER//[[:alpha:]]\'[[:alpha:]]/} == *\'* ]] && return 0
    BUFFER=${BUFFER//\'/\\\'}
  fi
  if [[ $BUFFER == *\? ]]; then
    local last=${BUFFER##* }
    local -a files=( ${~last}(N) )
    (( $#files )) || BUFFER=${BUFFER%\?}
  fi
}
if [[ -o zle ]] && autoload -Uz add-zle-hook-widget; then
  add-zle-hook-widget line-finish _fab_question_line
fi
