package main

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
)

type teamMember struct {
	UserID int64 `json:"user_id"`
	Email string `json:"email"`
	FullName string `json:"full_name"`
	Role string `json:"role"`
	Active bool `json:"active"`
}

func validStaffRole(role string) bool {
	return role == "manager" || role == "staff"
}

func (s *Server) listTeamMembers(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Query(`SELECT u.id,u.email,u.full_name,m.role,u.is_active
		FROM memberships m JOIN users u ON u.id=m.user_id
		WHERE m.tenant_id=? ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'manager' THEN 1 ELSE 2 END,u.full_name`,
		tenantIDFromRequest(r))
	if err != nil { return err }
	defer rows.Close()
	members := make([]teamMember,0)
	for rows.Next() {
		var m teamMember
		var active int
		if err:=rows.Scan(&m.UserID,&m.Email,&m.FullName,&m.Role,&active); err!=nil { return err }
		m.Active=active==1
		members=append(members,m)
	}
	if err:=rows.Err(); err!=nil { return err }
	return writeJSON(w,http.StatusOK,members)
}

// Add an existing Inventra account to the current business. Account creation
// and password setup remain the responsibility of the user's own registration.
func (s *Server) addTeamMember(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email string `json:"email"`
		Role string `json:"role"`
	}
	if err:=decode(w,r,&in); err!=nil { return err }
	in.Email=strings.ToLower(strings.TrimSpace(in.Email))
	in.Role=strings.ToLower(strings.TrimSpace(in.Role))
	if in.Email=="" || len(in.Email)>254 { return errf(422,"a valid email is required") }
	if !validStaffRole(in.Role) { return errf(422,"role must be manager or staff") }
	var userID int64
	err:=s.db.QueryRow(`SELECT id FROM users WHERE email=? AND is_active=1`,in.Email).Scan(&userID)
	if err==sql.ErrNoRows { return errf(http.StatusNotFound,"no active Inventra account exists for that email") }
	if err!=nil { return err }
	tenantID:=tenantIDFromRequest(r)
	if _,err=s.db.Exec(`INSERT INTO memberships(tenant_id,user_id,role) VALUES(?,?,?)`,tenantID,userID,in.Role); err!=nil {
		// Avoid driver-specific constraint parsing; check whether this is the
		// existing-membership case, otherwise preserve the underlying error.
		var existing int
		checkErr:=s.db.QueryRow(`SELECT COUNT(*) FROM memberships WHERE tenant_id=? AND user_id=?`,tenantID,userID).Scan(&existing)
		if checkErr==nil && existing>0 { return errf(http.StatusConflict,"this user is already a member of the business") }
		return err
	}
	var member teamMember
	var active int
	if err:=s.db.QueryRow(`SELECT u.id,u.email,u.full_name,m.role,u.is_active FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.tenant_id=? AND m.user_id=?`,tenantID,userID).Scan(&member.UserID,&member.Email,&member.FullName,&member.Role,&active); err!=nil { return err }
	member.Active=active==1
	return writeJSON(w,http.StatusCreated,member)
}

func (s *Server) updateTeamMemberRole(w http.ResponseWriter, r *http.Request) error {
	userID,err:=strconv.ParseInt(r.PathValue("userID"),10,64)
	if err!=nil || userID<1 { return errf(400,"invalid user ID") }
	if userID==identityUserID(r) { return errf(409,"you cannot change your own business role") }
	var in struct { Role string `json:"role"` }
	if err:=decode(w,r,&in); err!=nil { return err }
	in.Role=strings.ToLower(strings.TrimSpace(in.Role))
	if !validStaffRole(in.Role) { return errf(422,"role must be manager or staff; owner privileges cannot be assigned here") }
	res,err:=s.db.Exec(`UPDATE memberships SET role=? WHERE tenant_id=? AND user_id=? AND role<>'owner'`,in.Role,tenantIDFromRequest(r),userID)
	if err!=nil { return err }
	n,_:=res.RowsAffected()
	if n==0 { return errf(http.StatusNotFound,"staff or manager membership not found") }
	return writeJSON(w,http.StatusOK,map[string]any{"user_id":userID,"role":in.Role})
}

func (s *Server) removeTeamMember(w http.ResponseWriter, r *http.Request) error {
	userID,err:=strconv.ParseInt(r.PathValue("userID"),10,64)
	if err!=nil || userID<1 { return errf(400,"invalid user ID") }
	if userID==identityUserID(r) { return errf(409,"you cannot remove your own business membership") }
	res,err:=s.db.Exec(`DELETE FROM memberships WHERE tenant_id=? AND user_id=? AND role<>'owner'`,tenantIDFromRequest(r),userID)
	if err!=nil { return err }
	n,_:=res.RowsAffected()
	if n==0 { return errf(http.StatusNotFound,"staff or manager membership not found") }
	return writeJSON(w,http.StatusOK,map[string]any{"user_id":userID,"removed":true})
}

func identityUserID(r *http.Request) int64 {
	if identity,ok:=r.Context().Value(requestIdentityKey{}).(authIdentity); ok { return identity.UserID }
	return 0
}
