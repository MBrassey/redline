// Package places turns OpenStreetMap extracts into an offline gazetteer: every
// address, named place, and survival-relevant facility, searchable with no GPS.
package places

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"
	_ "modernc.org/sqlite"
)

// classify buckets OSM tags into the categories that matter after a collapse.
func classify(t osm.Tags) string {
	has := func(k, v string) bool { return t.Find(k) == v }
	switch {
	case has("shop", "car_parts"), has("shop", "car_repair"), has("shop", "tyres"), has("industrial", "scrap_yard"), has("amenity", "scrapyard"), has("landuse", "scrap_yard"), has("shop", "truck_repair"):
		return "parts"
	case has("amenity", "hospital"), has("amenity", "clinic"), has("amenity", "doctors"), has("amenity", "pharmacy"), has("amenity", "dentist"), has("amenity", "veterinary"), has("shop", "chemist"):
		return "medical"
	case has("natural", "spring"), has("man_made", "water_well"), has("amenity", "drinking_water"), has("man_made", "water_tower"), has("man_made", "water_works"), has("man_made", "reservoir_covered"):
		return "water"
	case has("amenity", "fuel"), has("man_made", "storage_tank"), has("industrial", "oil"):
		return "fuel"
	case has("shop", "supermarket"), has("shop", "convenience"), has("shop", "farm"), has("shop", "agrarian"), has("shop", "wholesale"), has("landuse", "greenhouse_horticulture"), has("man_made", "silo"):
		return "food"
	case has("shop", "hardware"), has("shop", "doityourself"), has("shop", "trade"), has("shop", "electrical"), has("shop", "electronics"), has("shop", "outdoor"), has("shop", "hunting"), has("shop", "weapons"), has("shop", "energy"):
		return "supply"
	case has("tourism", "wilderness_hut"), has("amenity", "shelter"), has("tourism", "alpine_hut"), has("amenity", "ranger_station"), has("tourism", "camp_site"), has("building", "bunker"), has("amenity", "fire_station"):
		return "shelter"
	case has("man_made", "mast"), has("man_made", "communications_tower"), has("tower:type", "communication"), has("amenity", "telephone"), has("telecom", "data_center"), has("building", "data_center"):
		return "comms"
	case has("waterway", "dam"), has("power", "plant"), has("power", "substation"), has("man_made", "wastewater_plant"):
		return "infrastructure"
	case t.Find("military") != "", has("landuse", "military"), has("plant:source", "nuclear"), has("aeroway", "aerodrome"):
		return "risk"
	case has("historic", "mine"), has("man_made", "mineshaft"), has("man_made", "adit"), has("landuse", "quarry"):
		return "mine"
	case has("place", "city"), has("place", "town"), has("place", "village"), has("place", "hamlet"), has("place", "locality"):
		return "place"
	case t.Find("natural") == "peak", has("mountain_pass", "yes"), has("natural", "saddle"):
		return "terrain"
	}
	return ""
}

type rec struct {
	name, addr, city, cat, detail string
	lat, lon                      float64
}

func address(t osm.Tags) (string, string) {
	n, s := t.Find("addr:housenumber"), t.Find("addr:street")
	return strings.TrimSpace(n + " " + s), strings.TrimSpace(t.Find("addr:city") + " " + t.Find("addr:state") + " " + t.Find("addr:postcode"))
}

func keep(t osm.Tags) (rec, bool) {
	cat := classify(t)
	addr, city := address(t)
	name := t.Find("name")
	if cat == "" && addr == "" {
		return rec{}, false
	}
	if cat == "" {
		cat = "address"
	}
	detail := ""
	for _, k := range []string{"shop", "amenity", "man_made", "military", "power", "industrial", "natural", "place", "phone", "opening_hours"} {
		if v := t.Find(k); v != "" {
			detail += k + "=" + v + " "
		}
	}
	return rec{name: name, addr: addr, city: city, cat: cat, detail: strings.TrimSpace(detail)}, true
}

// Build merges .osm.pbf extracts into a SQLite gazetteer. Two passes per file:
// ways only carry node ids, so needed nodes are collected first to place them.
func Build(out string, pbfs []string) error {
	os.Remove(out)
	db, err := sql.Open("sqlite", out)
	if err != nil {
		return err
	}
	defer db.Close()
	db.Exec(`PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF;`)
	if _, err := db.Exec(`CREATE TABLE p(id INTEGER PRIMARY KEY, lat REAL, lon REAL, cat TEXT, name TEXT, addr TEXT, city TEXT, detail TEXT);
		CREATE INDEX p_ll ON p(cat, lat, lon);
		CREATE VIRTUAL TABLE s USING fts5(name, addr, city, cat, content='p', content_rowid='id', tokenize='porter unicode61');`); err != nil {
		return err
	}
	seen := map[string]bool{}
	total := 0
	tx, _ := db.Begin()
	ins, _ := tx.Prepare(`INSERT INTO p(lat,lon,cat,name,addr,city,detail) VALUES (?,?,?,?,?,?,?)`)
	emit := func(r rec) {
		key := fmt.Sprintf("%s|%s|%.4f|%.4f", r.name, r.addr, r.lat, r.lon)
		if seen[key] { // features on state borders appear in both extracts
			return
		}
		seen[key] = true
		ins.Exec(r.lat, r.lon, r.cat, r.name, r.addr, r.city, r.detail)
		total++
	}
	for _, pbf := range pbfs {
		fmt.Println("  places:", pbf)
		need := map[osm.NodeID]bool{}
		type wayRec struct {
			r   rec
			ids []osm.NodeID
		}
		var ways []wayRec
		if err := scan(pbf, func(o osm.Object) {
			if w, ok := o.(*osm.Way); ok {
				if r, ok := keep(w.Tags); ok {
					ids := w.Nodes.NodeIDs()
					ways = append(ways, wayRec{r, ids})
					for _, id := range ids {
						need[id] = true
					}
				}
			}
		}); err != nil {
			return err
		}
		coord := make(map[osm.NodeID][2]float64, len(need))
		if err := scan(pbf, func(o osm.Object) {
			if n, ok := o.(*osm.Node); ok {
				if need[n.ID] {
					coord[n.ID] = [2]float64{n.Lat, n.Lon}
				}
				if len(n.Tags) > 0 {
					if r, ok := keep(n.Tags); ok {
						r.lat, r.lon = n.Lat, n.Lon
						emit(r)
					}
				}
			}
		}); err != nil {
			return err
		}
		for _, w := range ways {
			var la, lo, c float64
			for _, id := range w.ids {
				if v, ok := coord[id]; ok {
					la += v[0]
					lo += v[1]
					c++
				}
			}
			if c > 0 {
				w.r.lat, w.r.lon = la/c, lo/c
				emit(w.r)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO s(s) VALUES('rebuild'); INSERT INTO s(s) VALUES('optimize');`)
	fmt.Printf("gazetteer: %d features\n", total)
	return err
}

func scan(path string, f func(osm.Object)) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	sc := osmpbf.New(context.Background(), fh, 8)
	defer sc.Close()
	for sc.Scan() {
		f(sc.Object())
	}
	return sc.Err()
}

type Place struct {
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Cat    string  `json:"cat"`
	Name   string  `json:"name"`
	Addr   string  `json:"addr"`
	City   string  `json:"city"`
	Detail string  `json:"detail"`
	KM     float64 `json:"km,omitempty"`
	Brg    float64 `json:"bearing,omitempty"`
}

type Gazetteer struct{ DB *sql.DB }

func Open(path string) *Gazetteer {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		return nil
	}
	return &Gazetteer{db}
}

func (g *Gazetteer) rows(q string, a ...any) []Place {
	rows, err := g.DB.Query(q, a...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Place
	for rows.Next() {
		var p Place
		rows.Scan(&p.Lat, &p.Lon, &p.Cat, &p.Name, &p.Addr, &p.City, &p.Detail)
		out = append(out, p)
	}
	return out
}

// Search does prefix-tolerant lookup of addresses and names.
func (g *Gazetteer) Search(q string, n int) []Place {
	var t []string
	for _, w := range strings.Fields(q) {
		t = append(t, `"`+strings.ReplaceAll(w, `"`, "")+`"*`)
	}
	return g.rows(`SELECT p.lat,p.lon,p.cat,p.name,p.addr,p.city,p.detail FROM s JOIN p ON p.id=s.rowid WHERE s MATCH ? ORDER BY bm25(s) LIMIT ?`, strings.Join(t, " "), n)
}

// Nearby returns the closest features of a category with distance and true
// bearing, the two numbers you can walk on with a compass.
func (g *Gazetteer) Nearby(lat, lon float64, cat string, n int) []Place {
	var out []Place
	for _, deg := range []float64{0.25, 1, 4} {
		dLon := deg / math.Max(math.Cos(lat*math.Pi/180), 0.2)
		out = g.rows(`SELECT lat,lon,cat,name,addr,city,detail FROM p WHERE cat=? AND lat BETWEEN ? AND ? AND lon BETWEEN ? AND ?`, cat, lat-deg, lat+deg, lon-dLon, lon+dLon)
		if len(out) >= n {
			break
		}
	}
	for i := range out {
		out[i].KM, out[i].Brg = Vector(lat, lon, out[i].Lat, out[i].Lon)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].KM < out[j-1].KM; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Vector is great-circle distance in km and initial true bearing.
func Vector(lat1, lon1, lat2, lon2 float64) (km, brg float64) {
	r := math.Pi / 180
	p1, p2, dl := lat1*r, lat2*r, (lon2-lon1)*r
	a := math.Pow(math.Sin((p2-p1)/2), 2) + math.Cos(p1)*math.Cos(p2)*math.Pow(math.Sin(dl/2), 2)
	km = 6371 * 2 * math.Asin(math.Sqrt(a))
	brg = math.Atan2(math.Sin(dl)*math.Cos(p2), math.Cos(p1)*math.Sin(p2)-math.Sin(p1)*math.Cos(p2)*math.Cos(dl)) / r
	return km, math.Mod(brg+360, 360)
}
