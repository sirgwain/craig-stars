//go:build !wasi && !wasm

package cs

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/sirgwain/craig-stars/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_getScanners(t *testing.T) {
	player := NewPlayer(1, NewRace().WithSpec(&rules)).WithTechLevels(TechLevel{3, 3, 3, 3, 3, 3}).withSpec(&rules)
	player.Num = 1

	type args struct {
		planets        []*Planet
		fleets         []*Fleet
		minefields     []*Minefield
		mineralPackets []*MineralPacket
	}
	tests := []struct {
		name string
		args args
		want []scanner
	}{
		{"Single Planet", args{planets: []*Planet{NewPlanet().WithPlayerNum(1).WithScanner(true)}}, []scanner{
			{Range: 150, RangePen: 0, CloakReductionFactor: 1},
		}},
		{"Single Long Range Scout", args{fleets: []*Fleet{testLongRangeScout(player).withPlayerNum(1)}}, []scanner{
			{Range: 66, RangePen: 30, CloakReductionFactor: 1},
		}},
		{"Planet and Scout same position", args{
			planets: []*Planet{NewPlanet().WithPlayerNum(1).WithScanner(true)},
			fleets:  []*Fleet{testLongRangeScout(player).withPlayerNum(1)},
		}, []scanner{
			{Range: 150, RangePen: 30, CloakReductionFactor: 1},
		}},
		{"Planet and Scout, diff position", args{
			planets: []*Planet{NewPlanet().WithPlayerNum(1).WithScanner(true)},
			fleets:  []*Fleet{testLongRangeScout(player).withPlayerNum(1).withPosition(Vector{1, 1})},
		}, []scanner{
			{Range: 150, RangePen: 0, CloakReductionFactor: 1},
			{Range: 66, RangePen: 30, Position: Vector{1, 1}, CloakReductionFactor: 1},
		}},
		{"Planet and two fleets, diff position", args{
			planets: []*Planet{NewPlanet().WithPlayerNum(1).WithScanner(true)},
			fleets: []*Fleet{
				testLongRangeScout(player).withPlayerNum(1).withPosition(Vector{1, 1}),
				testSmallFreighter(player).withPlayerNum(1).withPosition(Vector{1, 1}),
			},
		}, []scanner{
			{Range: 150, RangePen: 0, CloakReductionFactor: 1},
			{Range: 66, RangePen: 30, Position: Vector{1, 1}, CloakReductionFactor: 1},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// planet scanners come from the spec
			for _, planet := range tt.args.planets {
				planet.Spec = ComputePlanetSpec(&rules, player, planet)
			}
			scan := playerScanner{&Universe{
				Planets:        tt.args.planets,
				Fleets:         tt.args.fleets,
				MineralPackets: tt.args.mineralPackets,
				Minefields:     tt.args.minefields,
			}, &rules, player, []*Player{player}, make(map[int]bool), newDiscoverer(testLogger, player)}
			if got := scan.getScanners(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("getScanners() = \n%v, want \n%v", got, tt.want)
			}
		})
	}
}

func Test_getStargateScanners(t *testing.T) {

	// get stargate scanner for a single planet/player with stargate
	type args struct {
		planet   *Planet
		player   *Player
		stargate *TechHullComponent
	}
	tests := []struct {
		name string
		args args
		want []scanner
	}{
		{
			"Single Planet, starbase with no gate",
			args{planet: NewPlanet(), player: NewPlayer(1, NewRace().WithSpec(&rules))},
			[]scanner{},
		},
		{
			"Single Planet, starbase with 100/250 gate, not IT",
			args{planet: NewPlanet(), player: NewPlayer(1, NewRace().WithSpec(&rules)), stargate: &Stargate100_250},
			[]scanner{},
		},
		{
			"Single Planet, starbase with 100/250 gate, IT",
			args{planet: NewPlanet(), player: NewPlayer(1, NewRace().WithPRT(IT).WithSpec(&rules)), stargate: &Stargate100_250},
			[]scanner{{RangePen: 250, CloakReductionFactor: 1}},
		},
		{
			"Single Planet, starbase with 100/any gate, IT",
			args{planet: NewPlanet(), player: NewPlayer(1, NewRace().WithPRT(IT).WithSpec(&rules)), stargate: &Stargate100_Any},
			[]scanner{{RangePen: math.MaxInt16, CloakReductionFactor: 0}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// planet scanners come from the spec
			planet := tt.args.planet
			player := tt.args.player
			player.Num = 1
			planet.PlayerNum = player.Num

			starbase := testSpaceStation(player, planet)
			if tt.args.stargate != nil {
				design := starbase.Tokens[0].design
				design.Slots = append(design.Slots, ShipDesignSlot{HullComponent: tt.args.stargate.Name, HullSlotIndex: 1, Quantity: 1})
				design.Spec, _ = ComputeShipDesignSpec(&rules, player.TechLevels, player.Race.Spec, design)
				starbase.Spec = ComputeFleetSpec(&rules, player, starbase)
			}
			planet.Starbase = starbase

			planet.Spec = ComputePlanetSpec(&rules, player, planet)

			scan := playerScanner{&Universe{
				Planets: []*Planet{planet},
			}, &rules, player, []*Player{player}, make(map[int]bool), newDiscoverer(testLogger, player)}
			if got := scan.getStarGateScanners(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("getScanners() = \n%v, want \n%v", got, tt.want)
			}
		})
	}
}

func Test_fleetInScannerRange(t *testing.T) {
	player := NewPlayer(1, NewRace().WithSpec(&rules)).WithTechLevels(TechLevel{3, 3, 3, 3, 3, 3}).withSpec(&rules)

	type args struct {
		player  *Player
		fleet   *Fleet
		scanner scanner
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			"fleet at 0, 0 in scan range with 0 range scanner",
			args{
				player,
				testLongRangeScout(player).withPosition(Vector{0, 0}),
				scanner{Range: 0, RangePen: NoScanner, CloakReductionFactor: 1},
			},
			true,
		},
		{
			"fleet at 30, 0 in scan range with 30 range scanner",
			args{
				player,
				testLongRangeScout(player).withPosition(Vector{30, 0}),
				scanner{Range: 30, RangePen: NoScanner, CloakReductionFactor: 1},
			},
			true,
		},
		{
			"fleet at 31, 0 not in scan range with 30 range scanner",
			args{
				player,
				testLongRangeScout(player).withPosition(Vector{31, 0}),
				scanner{Range: 30, RangePen: NoScanner, CloakReductionFactor: 1},
			},
			false,
		},
		{
			"35% cloaked fleet at 66, 0 not in scan range with 100 range scanner",
			args{
				player,
				testCloakedScout(player).withPosition(Vector{66, 0}),
				scanner{Range: 100, RangePen: NoScanner, CloakReductionFactor: 1},
			},
			false,
		},
		{
			"35% cloaked fleet at 65, 0 in scan range with 100 range scanner",
			args{
				player,
				testCloakedScout(player).withPosition(Vector{65, 0}),
				scanner{Range: 100, RangePen: NoScanner, CloakReductionFactor: 1},
			},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan := playerScanner{player: tt.args.player}
			if got := scan.fleetInScannerRange(tt.args.fleet, tt.args.scanner); got != tt.want {
				t.Errorf("fleetInScannerRange() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_updateFleetTargets(t *testing.T) {
	warpSpeed := 5
	type args struct {
		fleetPosition   Vector
		targetPosition  Vector
		targetDestroyed bool
	}
	tests := []struct {
		name string
		args args
		want []Waypoint
	}{
		{
			name: "fleet still in range, no change",
			args: args{fleetPosition: Vector{0, 0}, targetPosition: Vector{10, 0}},
			want: []Waypoint{
				NewPositionWaypoint(Vector{}, warpSpeed),
				NewFleetWaypoint(Vector{10, 0}, 1, 2, "Target", warpSpeed),
			},
		},
		{
			name: "fleet out of range, make position waypoint",
			args: args{fleetPosition: Vector{0, 0}, targetPosition: Vector{1000, 0}},
			want: []Waypoint{
				NewPositionWaypoint(Vector{}, warpSpeed),
				NewPositionWaypoint(Vector{1000, 0}, warpSpeed),
			},
		},
		{
			name: "fleet destroyed, but was at our location",
			args: args{fleetPosition: Vector{0, 0}, targetPosition: Vector{0, 0}, targetDestroyed: true},
			want: []Waypoint{
				NewPositionWaypoint(Vector{}, warpSpeed),
			},
		},
	}
	for _, tt := range tests {

		t.Run(tt.name, func(t *testing.T) {
			s := SingleUnitScenario()
			s.Players = append(s.Players, ScenarioPlayer{
				Designs: Designs(DesignLongRangeScout),
				Fleets:  []ScenarioFleet{{Name: "Target", Design: "Long Range Scout", Position: tt.args.targetPosition}},
			})
			u := newTestUniverse(t, s)
			game, player, fleet, enemyFleet := u.Game, u.Player(1), u.Fleet("Long Range Scout #1"), u.Fleet("Target")

			// target the enemty fleet
			fleet.Waypoints = []Waypoint{
				NewPositionWaypoint(tt.args.fleetPosition, 5),
				NewFleetWaypoint(enemyFleet.Position, enemyFleet.Num, enemyFleet.PlayerNum, enemyFleet.Name, 5),
			}

			enemyFleet.Delete = tt.args.targetDestroyed
			game.buildMaps(game.Players)
			player.clearTransientIntel()
			scan := newPlayerScanner(game.Universe, game.Players, &game.Rules, player)
			scan.scan()
			// check the waypoints returned vs what we want
			got := fleet.Waypoints
			test.CompareAsJSON(t, got, tt.want)
		})
	}
}

func Test_scanPlanetWithStargates(t *testing.T) {
	gatedStation := Designs(DesignSpaceStation)[0] // copy, so the preset is untouched
	gatedStation.Slots = append(gatedStation.Slots, ShipDesignSlot{HullComponent: Stargate100_250.Name, HullSlotIndex: 1, Quantity: 1})
	u := newTestUniverse(t, TestScenario{
		Players: []ScenarioPlayer{{Player: NewPlayer(1, NewRace().WithPRT(IT)), Designs: Designs(gatedStation)}, {Designs: Designs(gatedStation)}},
		Planets: []ScenarioPlanet{
			{Name: "Planet 1", Owner: 1, Starbase: gatedStation.Name, Cargo: Cargo{Colonists: 2500}},
			{Name: "Planet 2", Owner: 2, Starbase: gatedStation.Name, Position: Vector{500, 500}, Cargo: Cargo{Colonists: 2500}},
		},
	})
	game, player1, planet2 := u.Game, u.Player(1), u.Planet("Planet 2")
	starbase2 := planet2.Starbase
	scan := playerScanner{game.Universe, &game.Rules, player1, game.Players, make(map[int]bool), newDiscoverer(testLogger, player1)}

	// first test a faraway planet
	planet2.Position = Vector{500, 500}
	starbase2.Position = planet2.Position
	scan.scanPlanets([]scanner{}, []scanner{}, scan.getStarGateScanners())

	// player1's starbase should scan player2's starbase
	assert.Equal(t, ReportAgeUnexplored, player1.PlanetIntels[1].ReportAge)

	// now test a close up planet
	planet2.Position = Vector{250, 0}
	starbase2.Position = planet2.Position
	scan.scanPlanets([]scanner{}, []scanner{}, scan.getStarGateScanners())

	// player1's starbase should scan player2's starbase and therefore planet
	assert.Equal(t, planet2.Hab, player1.PlanetIntels[1].Hab)
	assert.Equal(t, planet2.MineralConcentration, player1.PlanetIntels[1].MineralConcentration)

}

func Test_scanWormholes(t *testing.T) {
	type fields struct {
		wormholes []*Wormhole
		intel     []*Wormhole
	}
	type args struct {
		scanners []scanner
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   []*Wormhole
	}{
		{
			name:   "scan wormhole",
			fields: fields{wormholes: []*Wormhole{newWormhole(Vector{}, 1, WormholeStabilityStable)}},
			args:   args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want:   []*Wormhole{{MapObject: MapObject{Type: MapObjectTypeWormhole, Num: 1}, Stability: WormholeStabilityStable}},
		},
		{
			name: "forget deleted wormhole",
			fields: fields{
				wormholes: []*Wormhole{{MapObject: MapObject{Num: 1, Type: MapObjectTypeWormhole, Delete: true}}},
				intel:     []*Wormhole{{MapObject: MapObject{Type: MapObjectTypeWormhole, Num: 1}, Stability: WormholeStabilityStable}},
			},
			args: args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want: []*Wormhole{},
		},
		{
			name: "forget wormhole we scanned again that no longer exists in universe",
			fields: fields{
				intel: []*Wormhole{{MapObject: MapObject{Type: MapObjectTypeWormhole, Num: 1}, Stability: WormholeStabilityStable}},
			},
			args: args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want: []*Wormhole{},
		},
		{
			name:   "wormhole 75%cloaked, out of range",
			fields: fields{wormholes: []*Wormhole{newWormhole(Vector{int(math.Ceil(50 * .75)), 0}, 1, WormholeStabilityStable)}},
			args:   args{[]scanner{{Range: 50, CloakReductionFactor: 1}}}, // 50ly scanner
			want:   nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scenario := TestScenario{Players: []ScenarioPlayer{{}}}
			for _, wormhole := range tt.fields.wormholes {
				scenario.Wormholes = append(scenario.Wormholes, *wormhole)
			}
			u := newTestUniverse(t, scenario)
			player, players, universe := u.Player(1), u.Game.Players, u.Game.Universe
			player.WormholeIntels = tt.fields.intel

			// make a new scanner
			discoverer := newDiscoverer(testLogger, player)
			scan := playerScanner{universe, &rules, player, players, make(map[int]bool, len(player.Intels.PlayerIntels)), discoverer}
			scan.scanWormholes(tt.args.scanners)

			// check the waypoints returned vs what we want
			got := player.WormholeIntels
			test.CompareAsJSON(t, got, tt.want)

		})
	}
}

func Test_playerScan_fleetInScannerRange(t *testing.T) {
	type args struct {
		fleetCloak    int
		fleetPosition Vector
		scanner       scanner
	}
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "on top of each other",
			args: args{fleetPosition: Vector{}, scanner: scanner{Position: Vector{}, Range: 0, CloakReductionFactor: 1}},
			want: true,
		},
		{
			name: "too far away",
			args: args{fleetPosition: Vector{1, 0}, scanner: scanner{Position: Vector{}, Range: 0, CloakReductionFactor: 1}},
			want: false,
		},
		{
			name: "far but in scan range",
			args: args{fleetPosition: Vector{10, 0}, scanner: scanner{Position: Vector{}, Range: 10, CloakReductionFactor: 1}},
			want: true,
		},
		{
			name: "far but in pen scan range",
			args: args{fleetPosition: Vector{10, 0}, scanner: scanner{Position: Vector{}, RangePen: 10, CloakReductionFactor: 1}},
			want: true,
		},
		{
			name: "cloaked",
			args: args{
				fleetPosition: Vector{10, 0},
				fleetCloak:    50,
				scanner:       scanner{Position: Vector{}, RangePen: 10, CloakReductionFactor: 1},
			},
			want: false,
		},
		{
			name: "cloaked but in range",
			args: args{
				fleetPosition: Vector{5, 0},
				fleetCloak:    50,
				scanner:       scanner{Position: Vector{}, RangePen: 10, CloakReductionFactor: 1},
			},
			want: true,
		},
		{
			name: "cloaked with tachyon scanner",
			// 1 tachyon + 55% cloak is 52.25% effective cloaking, 47 dist is just in range
			args: args{
				fleetPosition: Vector{47, 0},
				fleetCloak:    55,
				scanner:       scanner{Position: Vector{}, RangePen: 100, CloakReductionFactor: math.Pow(.95, math.Sqrt(1))},
			},
			want: true,
		},
		{
			name: "cloaked with tachyon scanner, JUST out of range",
			// 1 tachyon + 55% cloak is 52.25% effective cloaking, 48 dist is just out of range
			args: args{
				fleetPosition: Vector{48, 0},
				fleetCloak:    55,
				scanner:       scanner{Position: Vector{}, RangePen: 100, CloakReductionFactor: math.Pow(.95, math.Sqrt(1))},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan := playerScanner{}
			player := testPlayer()
			fleet := NewFleet(player, 1, "fleet", []Waypoint{NewPositionWaypoint(Vector{}, 0)})
			fleet.Spec.CloakPercent = tt.args.fleetCloak
			fleet.Position = tt.args.fleetPosition

			if got := scan.fleetInScannerRange(fleet, tt.args.scanner); got != tt.want {
				t.Errorf("playerScan.fleetInScannerRange() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_scanMinefields(t *testing.T) {
	type fields struct {
		minefields []*Minefield
		intel      []*Minefield
	}
	type args struct {
		scanners []scanner
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   []*Minefield
	}{
		{
			name:   "scan minefield, 1 mine, 1ly radius",
			fields: fields{minefields: []*Minefield{newMinefield(testPlayer().WithNum(2), MinefieldTypeStandard, 1, 1, Vector{})}},
			args:   args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want: []*Minefield{{
				MapObject: MapObject{
					Type:      MapObjectTypeMinefield,
					PlayerNum: 2, Num: 1, Name: "Humanoids Standard Minefield #1"},
				MinefieldType: MinefieldTypeStandard, NumMines: 1},
			},
		},
		{
			name: "minefield 75% cloaked, out of range",
			// minefield is 13 away, but has a 10ly radius so the edge is only 3 away
			// it is not spotted with 75% cloaking (scanner range is 2.5 instead of 10)
			fields: fields{minefields: []*Minefield{newMinefield(testPlayer().WithNum(2), MinefieldTypeStandard, 100, 1, Vector{13, 0})}},
			args:   args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want:   nil,
		},
		{
			name: "minefield 75% cloaked, edge is in range",
			// minefield is 12 away, but has a 10ly radius so the edge is only 2 away
			// it is spotted even with 75% cloaking (scanner range is 2.5 instead of 10)
			fields: fields{minefields: []*Minefield{newMinefield(testPlayer().WithNum(2), MinefieldTypeStandard, 100, 1, Vector{12, 0})}},
			args:   args{[]scanner{{Range: 10, CloakReductionFactor: 1}}},
			want: []*Minefield{{
				MapObject: MapObject{
					Type:      MapObjectTypeMinefield,
					Position:  Vector{12, 0},
					PlayerNum: 2, Num: 1, Name: "Humanoids Standard Minefield #1"},
				MinefieldType: MinefieldTypeStandard, NumMines: 100},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scenario := TestScenario{Players: []ScenarioPlayer{{}, {}}}
			for _, minefield := range tt.fields.minefields {
				scenario.Players[1].Minefields = append(scenario.Players[1].Minefields, *minefield)
			}
			u := newTestUniverse(t, scenario)
			player, players, universe := u.Player(1), u.Game.Players, u.Game.Universe
			player.MinefieldIntels = tt.fields.intel

			// make a new scanner
			discoverer := newDiscoverer(testLogger, player)
			scan := playerScanner{universe, &rules, player, players, make(map[int]bool, len(player.Intels.PlayerIntels)), discoverer}
			scan.scanMinefields(tt.args.scanners)

			// check the waypoints returned vs what we want
			got := player.MinefieldIntels
			test.CompareAsJSON(t, got, tt.want)

		})
	}
}

// Allies who share their map pass on the players they know about, including ones they heard of
// from an ally of their own.
func Test_sharePlayerIntel(t *testing.T) {
	none := PlayerRelationship{Relation: PlayerRelationNeutral}
	share := PlayerRelationship{Relation: PlayerRelationFriend, ShareMap: true}
	players := make([]*Player, 4)
	for i := range players {
		players[i] = NewPlayer(int64(i+1), NewRace().WithPluralName(fmt.Sprintf("Race %d", i+1))).WithNum(i + 1)
		players[i].Relations = []PlayerRelationship{none, none, none, none}
	}
	for _, player := range players {
		player.Intels.PlayerIntels = player.defaultPlayerIntels(players)
		player.discoverer = newDiscovererWithAllies(testLogger, player, players)
	}
	// 2 shares with 1, 3 shares with 2, and only 3 has met 4
	players[1].Relations[0] = share
	players[2].Relations[1] = share
	for _, player := range players {
		player.discoverer = newDiscovererWithAllies(testLogger, player, players)
	}
	newDiscoverer(testLogger, players[2]).discoverPlayer(players[3])

	sharePlayerIntel(players)

	seen := func(player int) []bool {
		result := []bool{}
		for _, intel := range players[player-1].Intels.PlayerIntels {
			result = append(result, intel.Seen)
		}
		return result
	}
	// player 1 hears of everyone through the chain, with their race names
	assert.Equal(t, []bool{true, true, true, true}, seen(1))
	assert.Equal(t, "Race 4", players[0].Intels.PlayerIntels[3].RacePluralName)
	assert.Equal(t, []bool{false, true, true, true}, seen(2))
	// nobody shares with 3 or 4, so they learn nothing new
	assert.Equal(t, []bool{false, false, true, true}, seen(3))
	assert.Equal(t, []bool{false, false, false, true}, seen(4))
}

func Test_updateFleetTargetsAfterWormhole(t *testing.T) {
	for _, atExit := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep return to entrance", true: "drop redundant exit"}[atExit], func(t *testing.T) {
			player, fleet := wormholeRoute(t)
			position := Vector{100, 100}
			if atExit {
				position = Vector{1000, 100}
			}
			// A lost fleet target becomes a position waypoint. It is redundant only at the exit.
			fleet.Waypoints[2] = NewFleetWaypoint(position, 1, 2, "Lost fleet", 6)
			scan := playerScanner{player: player, universe: &Universe{Fleets: []*Fleet{fleet}}}
			scan.updateFleetTargets()
			if atExit {
				assert.Len(t, fleet.Waypoints, 2)
			} else {
				require.Len(t, fleet.Waypoints, 3)
				assert.Equal(t, MapObjectTypeNone, fleet.Waypoints[2].TargetType)
			}
		})
	}
}

func Test_scanPlanetsMineLayer(t *testing.T) {
	// same as the mini mine layer, minus the Bat Scanner (which would pen scan on its own)
	design := ShipDesign{Name: "Little Hen", Hull: MiniMineLayer.Name, Slots: []ShipDesignSlot{
		{HullComponent: QuickJump5.Name, HullSlotIndex: 1, Quantity: 1},
		{HullComponent: MineDispenser40.Name, HullSlotIndex: 2, Quantity: 2},
		{HullComponent: MineDispenser40.Name, HullSlotIndex: 3, Quantity: 2},
	}}

	tests := []struct {
		name        string
		task        WaypointTask
		minefieldAt Vector
		want        bool
	}{
		{"SD fleet laying mines into offset minefield discovers planet", WaypointTaskLayMinefield, Vector{103, 100}, true},
		{"control: not laying mines, planet stays unexplored", WaypointTaskNone, Vector{103, 100}, false},
		{"control: minefield centered on fleet discovers planet", WaypointTaskLayMinefield, Vector{100, 100}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, TestScenario{
				Players: []ScenarioPlayer{
					{
						Player:  NewPlayer(1, NewRace().WithPRT(SD)),
						Designs: Designs(design),
						Fleets: []ScenarioFleet{{
							Design:    design.Name,
							Position:  Vector{100, 100},
							Waypoints: []ScenarioWaypoint{{Position: Vector{100, 100}, Task: tt.task}},
						}},
						Minefields: []Minefield{*newMinefield(testPlayer().WithNum(1), MinefieldTypeStandard, 100, 1, tt.minefieldAt)},
					},
					{},
				},
				Planets: []ScenarioPlanet{
					{Name: "Planet 1", Owner: 1, Cargo: Cargo{Colonists: 2500}},
					{Name: "Planet 2", Owner: 2, Position: Vector{100, 100}, Cargo: Cargo{Colonists: 2500}},
				},
			})
			game, player1, planet2 := u.Game, u.Player(1), u.Planet("Planet 2")
			scan := playerScanner{game.Universe, &game.Rules, player1, game.Players, make(map[int]bool), newDiscoverer(testLogger, player1)}

			scan.scanPlanets(scan.getScanners(), []scanner{}, []scanner{})

			intel := player1.PlanetIntels[1]
			if tt.want {
				assert.Equal(t, 0, intel.ReportAge)
				assert.Equal(t, planet2.Hab, intel.Hab)
			} else {
				assert.Equal(t, ReportAgeUnexplored, intel.ReportAge)
			}
		})
	}
}

func Test_scanPlanetsCloakedStarbase(t *testing.T) {
	setup := func(t *testing.T, cloakPercent int) (*playerScanner, *Player, *Planet) {
		station := Designs(DesignSpaceStation)[0]
		u := newTestUniverse(t, TestScenario{
			Players: []ScenarioPlayer{{}, {Designs: Designs(station)}},
			Planets: []ScenarioPlanet{
				{Name: "Planet 1", Owner: 1, Cargo: Cargo{Colonists: 2500}},
				{Name: "Planet 2", Owner: 2, Starbase: station.Name, Position: Vector{100, 0}, Cargo: Cargo{Colonists: 2500}},
			},
		})
		player, planet := u.Player(1), u.Planet("Planet 2")
		planet.Starbase.Spec.CloakPercent = cloakPercent
		scan := &playerScanner{u.Game.Universe, &u.Game.Rules, player, u.Game.Players, make(map[int]bool), newDiscoverer(testLogger, player)}
		return scan, player, planet
	}
	penScanner := func(x int, rangePen int) scanner {
		return scanner{Position: Vector{x, 0}, Range: rangePen, RangePen: rangePen, CloakReductionFactor: 1}
	}
	tachyon := penScanner(0, 200)
	tachyon.CloakReductionFactor = .81

	tests := []struct {
		name         string
		cloakPercent int
		scanners     []scanner
		want         bool
	}{
		{"uncloaked", 0, []scanner{penScanner(0, 200)}, true},
		{"cloaked but close enough", 40, []scanner{penScanner(0, 200)}, true},
		{"hidden by its cloak", 60, []scanner{penScanner(0, 200)}, false},
		{"tachyon detectors don't help", 60, []scanner{tachyon}, false},
		{"a later scanner is close enough", 60, []scanner{penScanner(0, 200), penScanner(90, 50)}, true},
		{"fleet in orbit without a pen scanner", 98, []scanner{penScanner(0, 200), {Position: Vector{100, 0}, Range: 0, RangePen: NoScanner}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan, player, planet := setup(t, tt.cloakPercent)
			assert.NoError(t, scan.scanPlanets(tt.scanners, nil, nil))

			intel := player.PlanetIntels[1]
			assert.Equal(t, tt.want, intel.Spec.HasStarbase)
			assert.Equal(t, tt.want, intel.Spec.StarbaseDesignName != "")
			// the planet itself is never hidden
			assert.Equal(t, 0, intel.ReportAge)
			assert.Equal(t, planet.Hab, intel.Hab)
			assert.Equal(t, 2, intel.PlayerNum)
			assert.True(t, planet.Spec.HasStarbase)
		})
	}

	t.Run("a starbase seen this year isn't forgotten until next year", func(t *testing.T) {
		scan, player, planet := setup(t, 60)
		assert.NoError(t, scan.discoverer.discoverPlanetStarbase(planet))
		assert.NoError(t, scan.scanPlanets([]scanner{penScanner(0, 200)}, nil, nil))
		assert.True(t, player.PlanetIntels[1].Spec.HasStarbase)

		player.incrementReportAge()
		assert.NoError(t, scan.scanPlanets([]scanner{penScanner(0, 200)}, nil, nil))
		assert.False(t, player.PlanetIntels[1].Spec.HasStarbase)
	})
}

func Test_scanPlanetsCloakedStarbaseWithStargates(t *testing.T) {
	tests := []struct {
		name         string
		gate         *TechHullComponent
		targetGated  bool
		cloakPercent int
		pen          bool // also pen scan the planet from too far away to see the starbase
		wantPlanet   bool
		wantStarbase bool
	}{
		{"gate sees gate", &Stargate100_250, true, 20, false, true, true},
		{"cloak hides gate", &Stargate100_250, true, 98, false, false, false},
		{"unlimited gate ignores cloak", &Stargate100_Any, true, 98, false, true, true},
		{"unlimited gate ignores cloak of a pen scanned planet", &Stargate100_Any, true, 98, true, true, true},
		{"gates don't see starbases without gates", &Stargate100_Any, false, 98, true, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			station := func(gate *TechHullComponent) ShipDesign {
				design := Designs(DesignSpaceStation)[0]
				if gate != nil {
					design.Slots = append(slices.Clone(design.Slots), ShipDesignSlot{HullComponent: gate.Name, HullSlotIndex: 1, Quantity: 1})
				}
				return design
			}
			ours, theirs := station(tt.gate), station(nil)
			if tt.targetGated {
				theirs = station(&Stargate100_250)
			}
			u := newTestUniverse(t, TestScenario{
				Players: []ScenarioPlayer{{Player: NewPlayer(1, NewRace().WithPRT(IT)), Designs: Designs(ours)}, {Designs: Designs(theirs)}},
				Planets: []ScenarioPlanet{
					{Name: "Planet 1", Owner: 1, Starbase: ours.Name, Cargo: Cargo{Colonists: 2500}},
					{Name: "Planet 2", Owner: 2, Starbase: theirs.Name, Position: Vector{100, 0}, Cargo: Cargo{Colonists: 2500}},
				},
			})
			// far enough that even an unlimited gate would miss it if the cloak counted
			target := u.Planet("Planet 2")
			if tt.gate == &Stargate100_Any {
				target.Position = Vector{1000, 0}
				target.Starbase.Position = target.Position
			}
			target.Starbase.Spec.CloakPercent = tt.cloakPercent

			player := u.Player(1)
			// forget what the test universe already told us
			player.PlanetIntels[1].ReportAge = ReportAgeUnexplored
			player.PlanetIntels[1].Spec = PlanetSpec{}
			scan := playerScanner{u.Game.Universe, &u.Game.Rules, player, u.Game.Players, make(map[int]bool), newDiscoverer(testLogger, player)}
			scanners := []scanner{}
			if tt.pen {
				scanners = append(scanners, scanner{Range: 1000, RangePen: 1000, CloakReductionFactor: 1})
			}
			assert.NoError(t, scan.scanPlanets(scanners, nil, scan.getStarGateScanners()))
			assert.Equal(t, tt.wantPlanet, player.PlanetIntels[1].Explored())
			assert.Equal(t, tt.wantStarbase, player.PlanetIntels[1].Spec.HasStarbase)
		})
	}
}
