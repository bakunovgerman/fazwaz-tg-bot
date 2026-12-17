package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type screenRef struct {
	id    int
	nonce string
}

func (s *session) saveResultsScreen() {
	s.resultsScreen = screenRef{s.promptID, s.nonce}
	s.promptID = 0
}

func (s *session) restoreResultsScreen() {
	s.promptID, s.nonce = s.resultsScreen.id, s.resultsScreen.nonce
	s.resultsScreen = screenRef{}
	s.stage, s.unit = "results", 0
}

func backRow() []button { return []button{{"Назад", "back"}} }

func (b bot) back(ctx context.Context, id int64, s *session) {
	switch s.stage {
	case "detail":
		b.closeDetail(ctx, id, s)
	case "settings":
		b.closePrompt(ctx, id, s)
		s.filters, s.settings = s.applied, false
		s.restoreResultsScreen()
	case "results":
		b.promptFilter(ctx, id, s, "type")
	case "price_max":
		if s.settings {
			b.settingsScreen(ctx, id, s)
		} else {
			b.showBudget(ctx, id, s, "price_min", "")
		}
	case "price_min", "bedrooms", "type", "district", "subdistrict":
		if s.settings {
			b.settingsScreen(ctx, id, s)
			return
		}
		switch s.stage {
		case "price_min":
			b.menu(ctx, id, s)
		case "bedrooms":
			stage := "price_min"
			if s.filters.PriceMax != nil {
				stage = "price_max"
			}
			b.promptBudget(ctx, id, s, stage, "")
		case "type":
			b.promptFilter(ctx, id, s, "bedrooms")
		}
	}
}

func (b bot) openSettings(ctx context.Context, id int64, s *session) {
	s.saveResultsScreen()
	s.applied, s.settings = s.filters, true
	b.settingsScreen(ctx, id, s)
}

func (b bot) settingsScreen(ctx context.Context, id int64, s *session) {
	s.stage = "settings"
	f := s.filters
	price := "без ограничений"
	if f.PriceMin != nil && f.PriceMax != nil {
		price = fmt.Sprintf("%d–%d ₽/мес.", *f.PriceMin, *f.PriceMax)
	}
	label := func(stage string, values []string, empty string) string {
		var labels []string
		for _, v := range values {
			name := s.filterLabels[stage][v]
			if name == "" {
				name = v
			}
			labels = append(labels, name)
		}
		if len(labels) == 0 {
			return empty
		}
		return strings.Join(labels, ", ")
	}
	rows := [][]button{
		{{"Цена: " + price, "edit:price"}},
		{{"Спальни: " + label("bedrooms", filterSelection(f, "bedrooms"), "любое количество"), "edit:bedrooms"}},
		{{"Тип жилья: " + label("type", f.PropertyTypes, "любой"), "edit:type"}},
		{{"Район: " + label("district", filterSelection(f, "district"), "любой"), "edit:district"}},
	}
	subdistrict := "без района"
	if f.DistrictID != nil {
		subdistrict = label("subdistrict", filterSelection(f, "subdistrict"), "весь район")
	}
	rows = append(rows, []button{{"Подрайон: " + subdistrict, "edit:subdistrict"}},
		[]button{{"Применить", "apply"}}, backRow())
	b.screen(ctx, id, s, "Настройки поиска", rows...)
}

var filterOrder = []string{"bedrooms", "type", "district", "subdistrict"}

func filterSelection(f searchFilters, stage string) []string {
	switch stage {
	case "bedrooms":
		values := make([]string, 0, len(f.BedroomCounts))
		for _, v := range f.BedroomCounts {
			values = append(values, number(v))
		}
		return values
	case "type":
		return f.PropertyTypes
	case "district":
		if f.DistrictID != nil {
			return []string{number(*f.DistrictID)}
		}
	case "subdistrict":
		if f.SubdistrictID != nil {
			return []string{number(*f.SubdistrictID)}
		}
	}
	return nil
}

func setSelection(f *searchFilters, stage string, values []string) {
	switch stage {
	case "bedrooms":
		f.BedroomCounts = nil
		for _, v := range values {
			n, _ := strconv.ParseInt(v, 10, 64)
			f.BedroomCounts = append(f.BedroomCounts, n)
		}
	case "type":
		f.PropertyTypes = values
	case "district", "subdistrict":
		var value *int64
		if len(values) > 0 {
			n, _ := strconv.ParseInt(values[0], 10, 64)
			value = &n
		}
		if stage == "district" {
			f.DistrictID = value
		} else {
			f.SubdistrictID = value
		}
	}
}

func (b bot) filterOptions(ctx context.Context, s *session, f searchFilters, stage string) ([]string, error) {
	for _, field := range filterOrder[slices.Index(filterOrder, stage):] {
		setSelection(&f, field, nil)
	}
	var opts filterOptions
	if err := b.api.call(ctx, "/api/v1/filters?"+f.query().Encode(), nil, &opts); err != nil {
		return nil, err
	}
	var values []string
	labels := map[string]string{}
	switch stage {
	case "bedrooms":
		values = optionLabels(opts.Bedrooms, number, labels)
	case "type":
		values = optionLabels(opts.PropertyTypes, func(v string) string { return v }, labels)
	case "district":
		values = optionLabels(opts.Districts, number, labels)
	case "subdistrict":
		values = optionLabels(opts.Subdistricts, number, labels)
	}
	if s.filterLabels == nil {
		s.filterLabels = make(map[string]map[string]string)
	}
	if s.filterLabels[stage] == nil {
		s.filterLabels[stage] = labels
	} else {
		for value, label := range labels {
			s.filterLabels[stage][value] = label
		}
	}
	return values, nil
}

func optionLabels[T string | int64](opts []filterOption[T], encode func(T) string, labels map[string]string) []string {
	values := make([]string, 0, len(opts))
	for _, opt := range opts {
		v := encode(opt.Value)
		values = append(values, v)
		labels[v] = opt.Label
	}
	return values
}

func (b bot) promptFilter(ctx context.Context, id int64, s *session, stage string) {
	s.stage = stage
	if stage == "subdistrict" && s.filters.DistrictID == nil {
		b.screen(ctx, id, s, "Сначала выберите район в настройках поиска.", backRow())
		return
	}
	stopProgress := func() {}
	if stage == "type" {
		stopProgress = b.progress(ctx, id, s, func(dots int) string {
			return "🔎 <b>Загружаем параметры поиска" + strings.Repeat(".", dots) + "</b>"
		})
	}
	values, err := b.filterOptions(ctx, s, s.filters, stage)
	stopProgress()
	if err != nil {
		s.filterValues = nil
		b.screenHTML(ctx, id, s, serverErrorText, []button{{"🔄 Повторить", "retry_filter"}}, menuRow(), backRow())
		return
	}
	s.filterValues = values
	b.showFilter(ctx, id, s)
}

func (b bot) showFilter(ctx context.Context, id int64, s *session) {
	prompt := map[string]string{
		"bedrooms":    "Сколько спален нужно?",
		"type":        "Выберите тип жилья.",
		"district":    "Выберите район Пхукета.",
		"subdistrict": "Выберите подрайон или ищите по всему району.",
	}[s.stage]
	selected := filterSelection(s.filters, s.stage)
	var rows [][]button
	for _, v := range s.filterValues {
		label := s.filterLabels[s.stage][v]
		if slices.Contains(selected, v) {
			label = "✅ " + label
		}
		rows = append(rows, []button{{label, "set:" + v}})
	}
	switch s.stage {
	case "district":
		rows = append(rows, []button{{"Без района", "skip"}})
	case "subdistrict":
		rows = append(rows, []button{{"Весь район", "skip"}})
	default:
		rows = append(rows, []button{{"Далее", "next"}, {"Пропустить", "skip"}})
	}
	b.screen(ctx, id, s, prompt, append(rows, backRow())...)
}

func (b bot) updateFilters(ctx context.Context, id int64, s *session, f searchFilters, after int) bool {
	for _, stage := range filterOrder[after:] {
		selected := filterSelection(f, stage)
		if len(selected) == 0 {
			continue
		}
		if stage == "subdistrict" && f.DistrictID == nil {
			f.SubdistrictID = nil
			continue
		}
		options, err := b.filterOptions(ctx, s, f, stage)
		if err != nil {
			b.send(ctx, b.client, id, "Не удалось обновить фильтры. Повторите действие.", nil)
			return false
		}
		kept := slices.DeleteFunc(slices.Clone(selected), func(v string) bool { return !slices.Contains(options, v) })
		setSelection(&f, stage, kept)
	}
	s.filters = f
	return true
}

func (b bot) chooseFilter(ctx context.Context, id int64, s *session, value string) {
	if !slices.Contains(s.filterValues, value) {
		return
	}
	f := s.filters
	selected := filterSelection(f, s.stage)
	if s.stage == "bedrooms" || s.stage == "type" {
		if i := slices.Index(selected, value); i >= 0 {
			selected = slices.Delete(slices.Clone(selected), i, i+1)
		} else {
			selected = append(slices.Clone(selected), value)
		}
	} else {
		selected = []string{value}
	}
	setSelection(&f, s.stage, selected)
	if !b.updateFilters(ctx, id, s, f, slices.Index(filterOrder, s.stage)+1) {
		return
	}
	if s.stage == "district" || s.stage == "subdistrict" {
		b.settingsScreen(ctx, id, s)
		return
	}
	b.showFilter(ctx, id, s)
}

func (b bot) finishFilter(ctx context.Context, id int64, s *session, skip bool) {
	f := s.filters
	if s.stage == "price_min" || s.stage == "price_max" {
		f.PriceMin, f.PriceMax = nil, nil
		b.finishBudget(ctx, id, s, f)
		return
	}
	index := slices.Index(filterOrder, s.stage)
	if index < 0 {
		return
	}
	if skip {
		setSelection(&f, s.stage, nil)
		if !b.updateFilters(ctx, id, s, f, index+1) {
			return
		}
	}
	if s.settings {
		b.settingsScreen(ctx, id, s)
	} else if s.stage == "bedrooms" {
		b.promptFilter(ctx, id, s, "type")
	} else {
		s.page = 1
		b.results(ctx, id, s, true)
	}
}

func (b bot) promptBudget(ctx context.Context, id int64, s *session, stage, validation string) {
	s.priceMin = s.filters.PriceMin
	b.showBudget(ctx, id, s, stage, validation)
}

func (b bot) showBudget(ctx context.Context, id int64, s *session, stage, validation string) {
	s.stage = stage
	prompt := "💰 Минимальный бюджет (рублей в месяц). Введите целое число без знака ₽, например 75000."
	if stage == "price_max" {
		prompt = "💰 Максимальный бюджет (рублей в месяц). Введите целое число без знака ₽, например 120000."
	}
	if s.priceMin != nil {
		prompt += fmt.Sprintf("\n\nРанее указанный минимум: %d ₽/мес.", *s.priceMin)
	}
	if s.filters.PriceMax != nil {
		prompt += fmt.Sprintf("\nРанее указанный максимум: %d ₽/мес.", *s.filters.PriceMax)
	}
	if validation != "" {
		prompt = validation + "\n\n" + prompt
	}
	rows := [][]button{{{"Пропустить бюджет", "skip"}}}
	if (stage == "price_min" && s.priceMin != nil) || (stage == "price_max" && s.filters.PriceMax != nil) {
		rows = append(rows, []button{{"Оставить значение", "keep_price"}})
	}
	b.screen(ctx, id, s, prompt, append(rows, backRow())...)
}

func (b bot) budget(ctx context.Context, id int64, s *session, input string) {
	value, err := strconv.ParseInt(strings.Join(strings.Fields(input), ""), 10, 64)
	if err != nil || value < 0 {
		b.showBudget(ctx, id, s, s.stage, "Бюджет должен быть целым неотрицательным числом.")
		return
	}
	if s.stage == "price_min" {
		s.priceMin = &value
		b.showBudget(ctx, id, s, "price_max", "")
		return
	}
	if s.priceMin == nil || value < *s.priceMin {
		b.showBudget(ctx, id, s, s.stage, "Максимальный бюджет должен быть не ниже минимального.")
		return
	}
	f := s.filters
	f.PriceMin, f.PriceMax = s.priceMin, &value
	b.finishBudget(ctx, id, s, f)
}

func (b bot) finishBudget(ctx context.Context, id int64, s *session, f searchFilters) {
	if !b.updateFilters(ctx, id, s, f, 0) {
		return
	}
	if s.settings {
		b.settingsScreen(ctx, id, s)
	} else {
		b.promptFilter(ctx, id, s, "bedrooms")
	}
}
