package yapper

import "math/rand/v2"

var localTopics = map[string][]string{
	"santai": {
		"Bang, kalau tiba-tiba dikasih libur seminggu penuh tanpa kerjaan, rencana pertama mau ngapain?",
		"Menurut Abang, makanan paling wajib ada pas lagi begadang apa nih?",
		"Pernah gak sih ngalamin kejadian paling random minggu ini yang bikin ketawa sendiri?",
		"Tim bubur diaduk atau tim bubur gak diaduk nih Bang? Jangan sampai salah pilih kubu!",
		"Kalau bisa ngulang satu momen seru tahun ini, kira-kira mau balik ke momen yang mana Bang?",
		"Bang, lagu apa yang akhir-akhir ini paling sering keputar di kepala tanpa alasan?",
		"Lebih pilih kopi panas pagi-pagi atau es teh manis pas siang bolong nih?",
		"Ada film atau series yang belakangan ini bikin Abang kepikiran terus gak?",
	},
	"gaming": {
		"Bang, dari semua game yang pernah dimainin, game mana yang paling bikin emosi tapi tetep nagih?",
		"Kalau cuma boleh main satu game seumur hidup, Abang bakal pilih game apa?",
		"Menurut Abang, lebih seru main game solo santai atau mabar penuh drama bareng temen?",
		"Pernah gak Bang udah main jauh banget terus lupa nge-save atau kena mati konyol?",
		"Karakter game favorit Abang sepanjang masa siapa nih, dan kenapa?",
		"Lebih suka game dengan cerita dalem banget atau gameplay mekanik yang bikin mikir keras?",
		"Ada game jadul yang pengen banget Abang lihat versi remake-nya gak?",
	},
	"tech": {
		"Bang, setup meja kerja atau gaming impian Abang yang paling pengen di-upgrade apanya nih?",
		"Menurut Abang, fitur AI zaman sekarang paling kepake buat hal apa di keseharian?",
		"Lebih tim layar dual monitor atau satu monitor ultrawide aja Bang?",
		"Aplikasi atau tools di HP maupun PC yang paling gak bisa ditinggalin apa tuh Bang?",
		"Kalau lagi buntu ide pas ngoding atau bikin konten, biasanya Abang ngapain buat nyari inspirasi?",
		"Keyboard mechanical suara clicky berisik atau silent creamy nih pilihan Abang?",
	},
}

type topicBag struct {
	pools map[string][]string
}

func newTopicBag() *topicBag {
	return &topicBag{
		pools: make(map[string][]string),
	}
}

func (b *topicBag) next(category string) string {
	key := normalizeCategory(category)
	pool := b.pools[key]
	if len(pool) == 0 {
		pool = buildPool(key)
		rand.Shuffle(len(pool), func(i, j int) {
			pool[i], pool[j] = pool[j], pool[i]
		})
	}
	topic := pool[0]
	b.pools[key] = pool[1:]
	return topic
}

func normalizeCategory(cat string) string {
	switch cat {
	case "santai", "gaming", "tech":
		return cat
	default:
		return "all"
	}
}

func buildPool(key string) []string {
	if key != "all" {
		src := localTopics[key]
		out := make([]string, len(src))
		copy(out, src)
		return out
	}
	var out []string
	for _, list := range localTopics {
		out = append(out, list...)
	}
	return out
}
