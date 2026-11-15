package app

import "context"

type CompanyProjection struct {
	Companies      []Company       `json:"companies,omitempty"`
	CompanyMembers []CompanyMember `json:"companyMembers,omitempty"`
}

func loadCompanies(ctx context.Context, db rowsQuerier, id string) ([]Company, error) {
	cards, err := companyCards(ctx, db, id)
	if err != nil {
		return nil, err
	}
	out := make([]Company, 0, len(cards))
	for _, c := range cards {
		out = append(out, c.Company)
	}
	return out, nil
}

func loadCompanyProjection(ctx context.Context, db rowsQuerier) (CompanyProjection, error) {
	var p CompanyProjection
	var err error
	if p.Companies, err = loadCompanies(ctx, db, ""); err != nil {
		return p, err
	}
	p.CompanyMembers, err = companyMembers(ctx, db, "1=1")
	return p, err
}
