package main

import "github.com/mtgban/go-tcgplayer"

// nightlyCategory is one category catalog-dump.yml dumps every night, under
// the name its file is uploaded as: b2://mtgban-datastore/<name>/.
type nightlyCategory struct {
	Name     string `json:"name"`
	Category int    `json:"category"`
}

// nightly is the catalog-dump.yml matrix. The workflow reads it through
// -nightly, so a category's id is written here, as a constant, and nowhere
// else; the workflow's dispatch menu repeats only the names, and a test holds
// the two lists equal.
var nightly = []nightlyCategory{
	{"magic", tcgplayer.CategoryMagic},
	{"lorcana", tcgplayer.CategoryLorcana},
	{"riftbound", tcgplayer.CategoryRiftbound},
	{"onepiece", tcgplayer.CategoryOnePiece},
	{"yugioh", tcgplayer.CategoryYuGiOh},
	{"fleshandblood", tcgplayer.CategoryFleshAndBlood},
	{"pokemon", tcgplayer.CategoryPokemon},
	{"gundam", tcgplayer.CategoryGundam},
	{"palworld", tcgplayer.CategoryPalworld},
}
