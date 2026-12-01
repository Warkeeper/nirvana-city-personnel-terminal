package app

import (
	"fmt"
	"net/http"
)

func (s *Server) handleCompany(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var in struct {
		Company
		Department *string `json:"department"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Department != nil {
		in.Company.Department = *in.Department
	}
	state, err := s.store.saveCompany(r.Context(), in.Company, in.Department == nil)
	respond(w, state, err)
}

func (s *Server) handleCompanyMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var in MemberInput
	if !decodeJSON(w, r, &in) {
		return
	}
	state, err := s.store.SaveCompanyMember(r.Context(), in)
	respond(w, state, err)
}

func (s *Server) handleCompanyHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	id := r.URL.Query().Get("companyId")
	if id == "" {
		respond(w, nil, fmt.Errorf("%w: 请选择组织", ErrBadRequest))
		return
	}
	members, err := companyMembers(r.Context(), s.store.db, "m.company_id=?", id)
	respond(w, members, err)
}

func (s *Server) handleCompanyCandidates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	rows, err := s.store.db.QueryContext(r.Context(), `SELECT t.id,r.code,r.name,t.enter_at,t.stay_minutes FROM travel_records t
 JOIN residents r ON r.code=t.resident_code JOIN city_sessions c ON c.opened_at=t.session_opened_at
 WHERE c.closed_at IS NULL AND r.kind='player' AND t.canceled_at IS NULL
 ORDER BY t.enter_at DESC,t.id DESC`)
	if err != nil {
		respond(w, nil, err)
		return
	}
	defer rows.Close()
	candidates := []RoleDTO{}
	for rows.Next() {
		var p RoleDTO
		var mins int
		if err := rows.Scan(&p.TravelID, &p.Code, &p.Name, &p.EnterTime, &mins); err != nil {
			respond(w, nil, err)
			return
		}
		p.StayHours = float64(mins) / 60
		candidates = append(candidates, p)
	}
	respond(w, candidates, rows.Err())
}
