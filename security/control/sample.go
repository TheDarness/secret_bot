// Package control — НАВМИСНО вразливий контрольний приклад для перевірки працездатності сканера
// (ЛР №11, розділ «Дії за відсутності знахідок»). Це окремий Go-модуль: він не входить до
// збірки застосунку й не потрапляє в шаблон ./... основного модуля.
package control

import (
	"math/rand"
	"os"
	"os/exec"
)

func WeakToken() int { return rand.Int() } // очікується G404

func Run(userInput string) error {
	return exec.Command("sh", "-c", userInput).Run() // очікується G204
}

func Save(name string, data []byte) error {
	return os.WriteFile(name, data, 0o777) // очікується G306
}
