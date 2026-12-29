//go:build !wasi && !wasm

package cs

import (
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"log/slog"

	"github.com/sirgwain/craig-stars/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// many functions require a copy of the current game's rules.
// for testing, create a standard rules var every test can use
var rules = NewRulesWithSeed(0)
var testLogger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
	AddSource: true,
	Level:     slog.LevelDebug,
	ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	},
}))

type MockRand struct {
	int63Result int64
}

func (m MockRand) Seed(seed int64) {}

func (m MockRand) Int63() int64 {
	return m.int63Result
}

// newGeneratedGame generates a real universe like a new game does, with a fixed
// seed so the generated galaxy and every turn after it are the same each run.
func newGeneratedGame(t *testing.T) (Gamer, *Game, *Universe, *Player) {
	t.Helper()
	client := NewGamer()
	game := newSeededGame(*NewGameSettings())
	game.Area, _ = game.Rules.GetArea(game.Size)
	player := client.NewPlayer(1, *NewRace(), &game.Rules)
	player.AIControlled = true
	player.Num = 1
	universe, err := client.GenerateUniverse(game, []*Player{player})
	if err != nil {
		t.Fatal(err)
	}
	return client, game, universe, player
}

func Test_generateTurn(t *testing.T) {
	client, game, universe, player := newGeneratedGame(t)
	players := []*Player{player}

	// build a ship on the planet
	pmo := universe.GetPlayerMapObjects(player.Num)
	planet := pmo.Planets[0]
	planet.ProductionQueue = append([]ProductionQueueItem{{Type: QueueItemTypeShipToken, Quantity: 1, DesignNum: player.Designs[0].Num}}, planet.ProductionQueue...)

	startingFleets := len(universe.Fleets)

	if err := client.GenerateTurn(game, universe, players); err != nil {
		t.Fatal(err)
	}

	assert.Equal(t, 2401, game.Year)

	// should have intel about planets
	assert.Equal(t, len(universe.Planets), len(player.PlanetIntels))

	// should have built a new scout
	assert.Greater(t, len(universe.Fleets), startingFleets)

	// should have grown pop
	pmo = universe.GetPlayerMapObjects(player.Num)
	assert.Greater(t, pmo.Planets[0].exactPopulation(), player.Race.Spec.StartingPlanets[0].Population)
}

func Test_generateTurns(t *testing.T) {
	client, game, universe, player := newGeneratedGame(t)
	players := []*Player{player}

	// generate many turns
	numTurns := 10
	for i := 0; i < numTurns; i++ {
		if err := client.GenerateTurn(game, universe, players); err != nil {
			t.Fatal(err)
		}
		removeDeleted(universe)
	}

	assert.Equal(t, game.Rules.StartingYear+numTurns, game.Year)

	// should have fleets
	assert.True(t, len(universe.Fleets) > 0)

	// should have grown pop
	pmo := universe.GetPlayerMapObjects(player.Num)
	assert.Greater(t, pmo.Planets[0].exactPopulation(), player.Race.Spec.StartingPlanets[0].Population)

	// should have built factories
	assert.Greater(t, pmo.Planets[0].Factories, player.Race.Spec.StartingPlanets[0].Factories)

	// no victor
	assert.False(t, player.Victor)
	assert.False(t, game.VictorDeclared)
}

func Test_turn_grow(t *testing.T) {
	u := newTestUniverse(t, TestScenario{
		Players: []ScenarioPlayer{{}},
		Planets: []ScenarioPlanet{
			{Name: "Planet 1", Owner: 1, Cargo: Cargo{Colonists: 1000}},
			{Name: "Planet 2", Owner: 1, Hab: ScenarioValue(Hab{}), Cargo: Cargo{Colonists: 1000}},
			{Name: "Planet 3", Owner: 1, Hab: ScenarioValue(Hab{}), Cargo: Cargo{Colonists: 1}},
			{Name: "Planet 4", Owner: 1, Cargo: Cargo{Colonists: 24000}},
		}})
	planet1, planet2 := u.Planet("Planet 1"), u.Planet("Planet 2")
	planet3, planet4 := u.Planet("Planet 3"), u.Planet("Planet 4")
	u.Run((*turnGenerator).planetGrow)

	// #1 grows, #2 dies, #3 dies but can't go lower, #4 overpops a tad bit
	assert.Equal(t, 115_000, planet1.exactPopulation())
	assert.Equal(t, 95_500, planet2.exactPopulation())
	assert.Equal(t, 100, planet3.exactPopulation())
	assert.Equal(t, 2_304_000, planet4.exactPopulation())
}

func Test_turn_fleetTransferCargoInvade1(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPluralName("Attackers"))
	s.Players[1].Player = AIPlayer("Player 2").Player
	s.Players[1].Player.Race.PluralName = "Defenders"
	s.Players[0].Fleets[0].At = "Planet 2"
	s.Players[0].Fleets[0].Cargo = Cargo{Colonists: 5000}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{
		{
			To:             "Planet 2",
			Warp:           5,
			Task:           WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionUnloadAll}},
		},
	}

	u := newTestUniverse(t, s)
	player1, player2, fleet, planet := u.Player(1), u.Player(2), u.FleetFor(1, "Long Range Scout #1"), u.Planet("Planet 2")

	// transfer
	initialDefenders := planet.GetPopulation()
	u.GenerateTurn()
	for _, message := range append(u.Messages(1, PlayerMessageFleetInvadedPlanet), u.Messages(2, PlayerMessagePlanetInvaded)...) {
		assert.Equal(t, 500000, message.Spec.Invasion.Attackers)
		assert.Equal(t, initialDefenders, message.Spec.Invasion.Defenders)
	}

	// should have invaded the planet and taken it over
	assert.Equal(t, planet.PlayerNum, fleet.PlayerNum)
	assert.True(t, slices.ContainsFunc(player1.Messages, func(message PlayerMessage) bool {
		return message.Type == PlayerMessageFleetInvadedPlanet
	}))
	assert.True(t, slices.ContainsFunc(player2.Messages, func(message PlayerMessage) bool {
		return message.Type == PlayerMessagePlanetInvaded
	}))

	// make sure player one knows they lost their planet
	assert.True(t, slices.ContainsFunc(player2.PlanetIntels, func(p *Planet) bool {
		return p.Num == planet.Num && p.PlayerNum == player1.Num
	}))

}

func Test_turn_fleetTransferCargoInvadeStarbase(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPluralName("Attackers"))
	s.Players[1].Player = AIPlayer("Player 2").Player
	s.Players[1].Player.Race.PluralName = "Defenders"
	s.Players[0].Fleets[0].At = "Planet 2"
	s.Players[0].Fleets[0].Cargo = Cargo{Colonists: 5000}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{
		{
			To:             "Planet 2",
			Warp:           5,
			Task:           WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionUnloadAll}},
		},
	}
	s.Players[1].Designs = append(s.Players[1].Designs, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})
	s.Planets[1].Starbase = "Starbase"

	u := newTestUniverse(t, s)
	player1, player2, fleet, planet := u.Player(1), u.Player(2), u.FleetFor(1, "Long Range Scout #1"), u.Planet("Planet 2")
	numInvaders := 5000

	// transfer
	u.GenerateTurn()

	// should not have invaded the planet because we have a starbase
	assert.Equal(t, planet.PlayerNum, player2.Num)
	assert.Equal(t, numInvaders, fleet.Cargo.Colonists)
	assert.False(t, slices.ContainsFunc(player1.Messages, func(message PlayerMessage) bool {
		return message.Type == PlayerMessageFleetInvadedPlanet
	}))
	assert.False(t, slices.ContainsFunc(player2.Messages, func(message PlayerMessage) bool {
		return message.Type == PlayerMessagePlanetInvaded
	}))
}

func Test_turn_fleetRoute(t *testing.T) {
	s := SingleUnitScenario()
	s.Planets = append(s.Planets, ScenarioPlanet{Name: "Planet 2", Position: Vector{10, 10}})
	s.Planets[0].RouteTo = "Planet 2"
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1", Task: WaypointTaskRoute}}
	u := newTestUniverse(t, s)
	player, target, fleet := u.Player(1), u.Planet("Planet 2"), u.Fleet("Long Range Scout #1")

	// route to planet 2
	// move
	u.Run((*turnGenerator).fleetRoute)

	assert.Equal(t, 2, len(fleet.Waypoints))
	assert.Equal(t, target.Num, fleet.Waypoints[1].TargetNum)
	assert.Equal(t, target.Type, fleet.Waypoints[1].TargetType)
	assert.Equal(t, target.PlayerNum, fleet.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, 1, len(player.Messages))
}

func Test_turn_fleetMove(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1"}, {Position: Vector{10, 10}, Warp: 5}}
		u := newTestUniverse(t, s)
		game, planet, fleet := u.Game, u.Planet("Planet 1"), u.Fleet("Long Range Scout #1")

		// move to place
		u.Run((*turnGenerator).fleetMove)

		// should have consumed that waypoint and moved to the space
		assert.Equal(t, 1, len(fleet.Waypoints))
		assert.Equal(t, Vector{10, 10}, fleet.Position)
		assert.Equal(t, 1, len(game.getMapObjectsAtPosition(planet.Position)))
		assert.Equal(t, 1, len(game.getMapObjectsAtPosition(fleet.Position)))
	})

	t.Run("Repeat Orders", func(t *testing.T) {
		load := ScenarioWaypoint{
			To:             "Planet 1",
			Warp:           5,
			Task:           WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{Ironium: WaypointTransportTask{Action: TransportActionLoadAll}},
		}
		s := singleFleetScenario(DesignSmallFreighter)
		s.Planets[0].Cargo = Cargo{1000, 1000, 1000, 1000}
		s.Players[0].Fleets = []ScenarioFleet{{Design: "Small Freighter", At: "Planet 1", RepeatOrders: true, Waypoints: []ScenarioWaypoint{
			load,
			{
				Position:       Vector{50, 0},
				Warp:           5,
				Task:           WaypointTaskTransport,
				TransportTasks: WaypointTransportTasks{Ironium: WaypointTransportTask{Action: TransportActionUnloadAll}},
			},
			// come back to load again, like Stars!
			load,
		}}}
		u := newTestUniverse(t, s)
		game, planet, fleet := u.Game, u.Planet("Planet 1"), u.Fleet("Small Freighter #1")

		// move one year
		u.GenerateTurn()

		// should have loaded, moved, but still have waypoints
		assert.Equal(t, 120, fleet.Cargo.Ironium)
		assert.Equal(t, 880, planet.Cargo.Ironium)
		assert.Equal(t, Vector{25, 0}, fleet.Position)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate the second turn, should move to dest and unload, and the dest goes to the end of the orders
		u.GenerateTurn()
		assert.Equal(t, 0, fleet.Cargo.Ironium)
		assert.Equal(t, Vector{50, 0}, fleet.Position)
		assert.Equal(t, 3, len(fleet.Waypoints))
		assert.Equal(t, Vector{50, 0}, fleet.Waypoints[2].Position)
		// should have created salvage with ironium drop
		salvage := game.Salvages[0]
		assert.Equal(t, 120, salvage.Cargo.Ironium)

		// generate the third turn, should move back towards planet
		u.GenerateTurn()
		assert.Equal(t, Vector{25, 0}, fleet.Position)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate a fourth turn, should arrive at planet and load ironium
		u.GenerateTurn()
		assert.Equal(t, Vector{0, 0}, fleet.Position)
		assert.Equal(t, 120, fleet.Cargo.Ironium)
		assert.Equal(t, 760, planet.Cargo.Ironium)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate a fifth turn, should move again towards dest
		u.GenerateTurn()
		assert.Equal(t, Vector{25, 0}, fleet.Position)
		assert.Equal(t, 3, len(fleet.Waypoints))
	})

	t.Run("Repeat Orders don't repeat a single waypoint", func(t *testing.T) {
		s := singleFleetScenario(DesignSmallFreighter)
		s.Players[0].Fleets = []ScenarioFleet{{Design: "Small Freighter", At: "Planet 1", RepeatOrders: true, Waypoints: []ScenarioWaypoint{
			{To: "Planet 1", Warp: 5},
			{Position: Vector{20, 0}, Warp: 5},
		}}}
		u := newTestUniverse(t, s)
		fleet := u.Fleet("Small Freighter #1")

		u.GenerateTurn()
		assert.Equal(t, Vector{20, 0}, fleet.Position)
		assert.Equal(t, 1, len(fleet.Waypoints))
	})

	t.Run("TransportRepeat", func(t *testing.T) {
		s := singleFleetScenario(DesignGalleon)
		s.Planets = []ScenarioPlanet{
			{Name: "Planet 1", Owner: 1, Cargo: Cargo{1000, 1000, 1000, 10000}, Mines: 0},
			{
				Name:          "Planet 2",
				Owner:         1,
				Position:      Vector{10, 0},
				Cargo:         Cargo{Colonists: 25},
				Concentration: ScenarioValue(Mineral{}),
			},
		}
		load := ScenarioWaypoint{
			To:             "Planet 1",
			Warp:           5,
			Task:           WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionLoadAll}},
		}
		s.Players[0].Fleets = []ScenarioFleet{{Design: "Galleon", At: "Planet 1", RepeatOrders: true, Waypoints: []ScenarioWaypoint{
			load,
			{
				To:             "Planet 2",
				Warp:           5,
				Task:           WaypointTaskTransport,
				TransportTasks: WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionSetWaypointTo, Amount: 2500}},
			},
			load,
		}}}
		u := newTestUniverse(t, s)
		planet1, planet2, fleet := u.Planet("Planet 1"), u.Planet("Planet 2"), u.Fleet("Galleon #1")

		// move one year
		u.GenerateTurn()

		// should have loaded, moved & dropped pop
		assert.Equal(t, 9150, planet1.Cargo.Colonists) // 10000-1000+150
		assert.Equal(t, Vector{10, 0}, fleet.Position)
		assert.Equal(t, Vector{10, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet2.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, 1028, planet2.Cargo.Colonists)
		assert.Equal(t, 75, planet2.PartialPopulation)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate the second turn, should move back to planet 1
		u.GenerateTurn()

		// should have arrived back at homeworld & loaded more pop
		assert.Equal(t, 8287, planet1.Cargo.Colonists)
		assert.Equal(t, Vector{0, 0}, fleet.Position)
		assert.Equal(t, Vector{0, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet1.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, 1000, fleet.Cargo.Colonists)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[1].TargetType)
		assert.Equal(t, planet2.Num, fleet.Waypoints[1].TargetNum)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate the third turn, should move back to planet2 and unload
		u.GenerateTurn()

		assert.Equal(t, 8499, planet1.Cargo.Colonists)
		assert.Equal(t, Vector{10, 0}, fleet.Position)
		assert.Equal(t, Vector{10, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet2.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, Cargo{}, fleet.Cargo)
		assert.Equal(t, 2360, planet2.Cargo.Colonists)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// generate a couple more turns, we should eventually stop unloading cargo due to the SetAmountTo and growth
		// p2 -> p1
		u.GenerateTurn()
		// p1 -> p2
		u.GenerateTurn()

		assert.Equal(t, 7956, planet1.Cargo.Colonists)
		assert.Equal(t, Vector{10, 0}, fleet.Position)
		assert.Equal(t, Vector{10, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet2.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, Cargo{Colonists: 1000}, fleet.Cargo) // we have leftover
		assert.Equal(t, 3121, planet2.Cargo.Colonists)       // planet is ready to go!
		assert.Equal(t, 3, len(fleet.Waypoints))

	})

	t.Run("Wait for %", func(t *testing.T) {
		s := singleFleetScenario(DesignGalleon)
		s.Planets = []ScenarioPlanet{
			{Name: "Planet 1", Owner: 1, Cargo: Cargo{100, 100, 100, 10000}, Mines: 300},
			{
				Name:          "Planet 2",
				Owner:         1,
				Position:      Vector{10, 0},
				Cargo:         Cargo{Colonists: 1000},
				Concentration: ScenarioValue(Mineral{}),
			},
		}
		load := ScenarioWaypoint{
			To:   "Planet 1",
			Warp: 5,
			Task: WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{
				Ironium:   WaypointTransportTask{Action: TransportActionWaitForPercent, Amount: 33},
				Boranium:  WaypointTransportTask{Action: TransportActionWaitForPercent, Amount: 33},
				Germanium: WaypointTransportTask{Action: TransportActionWaitForPercent, Amount: 34},
			},
		}
		s.Players[0].Fleets = []ScenarioFleet{{Design: "Galleon", At: "Planet 1", RepeatOrders: true, Waypoints: []ScenarioWaypoint{
			load,
			{
				To:   "Planet 2",
				Warp: 5,
				Task: WaypointTaskTransport,
				TransportTasks: WaypointTransportTasks{
					Ironium:   WaypointTransportTask{Action: TransportActionUnloadAll},
					Boranium:  WaypointTransportTask{Action: TransportActionUnloadAll},
					Germanium: WaypointTransportTask{Action: TransportActionUnloadAll},
				},
			},
			load,
		}}}
		u := newTestUniverse(t, s)
		planet1, planet2, fleet := u.Planet("Planet 1"), u.Planet("Planet 2"), u.Fleet("Galleon #1")

		// load and grow and wait
		u.GenerateTurn()

		// should have loaded all cargo, waited, then loaded what was mined after production
		assert.Equal(t, Vector{0, 0}, fleet.Position)
		assert.Equal(t, Vector{0, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet1.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, Cargo{330, 330, 340, 0}, fleet.Cargo)
		assert.Equal(t, 3, len(fleet.Waypoints))

		// our hold is full, so we move
		u.GenerateTurn()

		// should have loaded all cargo, and moved to planet2 to dump
		assert.Equal(t, Vector{10, 0}, fleet.Position)
		assert.Equal(t, Vector{10, 0}, fleet.Waypoints[0].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[0].TargetType)
		assert.Equal(t, planet2.Num, fleet.Waypoints[0].TargetNum)
		assert.Equal(t, Cargo{0, 0, 0, 0}, fleet.Cargo)
		assert.Equal(t, Mineral{330, 330, 340}, planet2.Cargo.ToMineral())
		assert.Equal(t, 3, len(fleet.Waypoints))
		// go back and load again from p1
		assert.Equal(t, Vector{0, 0}, fleet.Waypoints[1].Position)
		assert.Equal(t, MapObjectTypePlanet, fleet.Waypoints[1].TargetType)
		assert.Equal(t, planet1.Num, fleet.Waypoints[1].TargetNum)

	})

	t.Run("Stopped by minefield", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Player = NewPlayer(1, NewRace()).WithTechLevels(TechLevel{26, 26, 26, 26, 26, 26})
		s.Players = append(s.Players, ScenarioPlayer{
			Minefields: []Minefield{{MapObject: MapObject{Position: Vector{20, 0}}, MinefieldType: MinefieldTypeStandard, NumMines: 100}},
		})
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1"}, {Position: Vector{36, 0}, Warp: 6}}
		u := newTestUniverse(t, s)
		game, fleet, minefield := u.Game, u.Fleet("Long Range Scout #1"), u.Game.Minefields[0]
		stats := game.Rules.MinefieldStatsByType[MinefieldTypeStandard]
		stats.MaxSpeed, stats.ChanceOfHit, stats.MinDecay = 5, 1, 0
		game.Rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

		// let's go!!
		u.GenerateTurn()

		// we should have struck the minefield and lost the ship
		assert.True(t, fleet.Delete)
		assert.Len(t, u.Messages(1, PlayerMessageFleetMinefieldHit), 1)
		assert.Len(t, u.Messages(2, PlayerMessageFleetMinefieldHit), 1)

		// the Minefield should have lost some mines in the collision
		assert.Equal(t, 88, minefield.NumMines)
		assert.Equal(t, Vector{10, 0}, fleet.Position)
	})

	t.Run("Ships destroyed by mines leave salvage", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Player = NewPlayer(1, NewRace()).WithTechLevels(TechLevel{26, 26, 26, 26, 26, 26})
		s.Players[0].Designs = Designs(DesignSmallFreighter)
		s.Players[0].Fleets = []ScenarioFleet{{
			Design:    "Small Freighter",
			At:        "Planet 1",
			Fuel:      130,
			Cargo:     Cargo{Ironium: 100, Boranium: 50, Colonists: 10},
			Waypoints: []ScenarioWaypoint{{To: "Planet 1"}, {Position: Vector{36, 0}, Warp: 6}},
		}}
		s.Players = append(s.Players, ScenarioPlayer{
			Minefields: []Minefield{{MapObject: MapObject{Position: Vector{20, 0}}, MinefieldType: MinefieldTypeStandard, NumMines: 100}},
		})
		u := newTestUniverse(t, s)
		game, fleet := u.Game, u.Fleet("Small Freighter #1")
		stats := game.Rules.MinefieldStatsByType[MinefieldTypeStandard]
		stats.MaxSpeed, stats.ChanceOfHit = 5, 1
		game.Rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

		u.Run((*turnGenerator).fleetMove)

		// the freighter is destroyed where it hit the field and leaves its minerals, not its colonists
		assert.True(t, fleet.Delete)
		assert.Len(t, game.Salvages, 1)
		assert.Equal(t, Vector{10, 0}, game.Salvages[0].Position)
		assert.Equal(t, Cargo{Ironium: 100, Boranium: 50}, game.Salvages[0].Cargo)

		// the hit message says where, and points to the salvage, so the player can go to it
		messages := u.Messages(1, PlayerMessageFleetMinefieldHit)
		assert.Len(t, messages, 1)
		assert.Equal(t, Vector{10, 0}, messages[0].Spec.MinefieldDamage.Position)
		assert.Equal(t, game.Salvages[0].Num, messages[0].Spec.MinefieldDamage.SalvageNum)
	})

	t.Run("Ships without minerals destroyed by mines leave a little salvage", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Player = NewPlayer(1, NewRace()).WithTechLevels(TechLevel{26, 26, 26, 26, 26, 26})
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1"}, {Position: Vector{36, 0}, Warp: 6}}
		s.Players = append(s.Players, ScenarioPlayer{
			Minefields: []Minefield{{MapObject: MapObject{Position: Vector{20, 0}}, MinefieldType: MinefieldTypeStandard, NumMines: 100}},
		})
		u := newTestUniverse(t, s)
		game, fleet := u.Game, u.Fleet("Long Range Scout #1")
		stats := game.Rules.MinefieldStatsByType[MinefieldTypeStandard]
		stats.MaxSpeed, stats.ChanceOfHit = 5, 1
		game.Rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

		u.Run((*turnGenerator).fleetMove)

		// like Stars!, an empty fleet leaves 0-9kT of each mineral
		assert.True(t, fleet.Delete)
		require.Len(t, game.Salvages, 1)
		salvage := game.Salvages[0]
		assert.Equal(t, Vector{10, 0}, salvage.Position)
		assert.Greater(t, salvage.Cargo.Total(), 0)
		assert.Less(t, salvage.Cargo.Ironium, 10)
		assert.Less(t, salvage.Cargo.Boranium, 10)
		assert.Less(t, salvage.Cargo.Germanium, 10)
		assert.Zero(t, salvage.Cargo.Colonists)

		// both the fleet owner and the minefield owner are pointed to the salvage
		for _, playerNum := range []int{1, 2} {
			messages := u.Messages(playerNum, PlayerMessageFleetMinefieldHit)
			require.Len(t, messages, 1)
			assert.True(t, messages[0].Spec.MinefieldDamage.FleetDestroyed)
			assert.Equal(t, salvage.Num, messages[0].Spec.MinefieldDamage.SalvageNum)
		}
	})

	t.Run("Destroyed by minefield", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Player = NewPlayer(1, NewRace()).WithTechLevels(TechLevel{26, 26, 26, 26, 26, 26})
		s.Players = append(s.Players, ScenarioPlayer{
			Minefields: []Minefield{{MapObject: MapObject{Position: Vector{20, 0}}, MinefieldType: MinefieldTypeStandard, NumMines: 100}},
		})
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1"}, {Position: Vector{81, 0}, Warp: 9}}
		u := newTestUniverse(t, s)
		game, fleet, minefield := u.Game, u.Fleet("Long Range Scout #1"), u.Game.Minefields[0]
		stats := game.Rules.MinefieldStatsByType[MinefieldTypeStandard]
		stats.MaxSpeed, stats.ChanceOfHit, stats.MinDecay = 5, .25, 0
		game.Rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

		// let's go!!
		u.GenerateTurn()

		// we should have struck the minefield and lost the ship
		assert.True(t, fleet.Delete)
		assert.Len(t, u.Messages(1, PlayerMessageFleetMinefieldHit), 1)
		assert.Len(t, u.Messages(2, PlayerMessageFleetMinefieldHit), 1)

		// the Minefield should have lost some mines in the collision
		assert.Equal(t, 88, minefield.NumMines)
	})
}

func Test_turn_permaform(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(CA))
	s.Planets[0].Hab = ScenarioValue(Hab{49, 49, 49})
	u := newTestUniverse(t, s)
	game, planet := u.Game, u.Planet("Planet 1")

	// mock the random number generator to return temp as the hab to permaform
	rng := testRandom{}
	rng.addFloats(.05) // permaform chance
	rng.addInts(1)     // permaform temp
	game.Rules.random = &rng

	u.Run((*turnGenerator).permaform)

	// should have permaformed the planet temp in one direction
	assert.Equal(t, Hab{49, 50, 49}, planet.BaseHab)
	assert.Equal(t, Hab{49, 49, 49}, planet.Hab)
}

func Test_turn_permaformNone(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(CA))
	s.Planets[0].Hab = ScenarioValue(Hab{49, 49, 49})
	u := newTestUniverse(t, s)
	game, planet := u.Game, u.Planet("Planet 1")

	// mock the random number generator to return temp as the hab to permaform
	rng := testRandom{}
	rng.addFloats(.2) // no permaform
	game.Rules.random = &rng

	u.Run((*turnGenerator).permaform)

	// should have permaformed the planet temp in one direction
	assert.Equal(t, Hab{49, 49, 49}, planet.Hab)
}

func remoteMiningScenario(at string, owner int, design ShipDesign, task WaypointTask, prt PRT) TestScenario {
	s := singleFleetScenario(design)
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(prt))
	s.Players = append(s.Players, AIPlayer("Player 2"))
	s.Planets = append(s.Planets, ScenarioPlanet{Name: "Mine", Owner: owner})
	s.Players[0].Fleets[0].At = at
	s.Players[0].Fleets[0].Quantity = 2
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: at, Task: task}}
	return s
}

func Test_turn_fleetRemoteMine(t *testing.T) {
	tests := []struct {
		name            string
		scenario        TestScenario
		wantCargo       Cargo
		wantMessageType PlayerMessageType
	}{
		{
			"no task, do nothing",
			remoteMiningScenario("", 0, DesignLongRangeScout, WaypointTaskNone, JoaT),
			Cargo{},
			PlayerMessageNone,
		},
		{
			"no planet, invalid message",
			remoteMiningScenario("", 0, DesignLongRangeScout, WaypointTaskRemoteMining, JoaT),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidDeepSpace,
		},
		{
			"owned planet, invalid message",
			remoteMiningScenario("Mine", 2, DesignLongRangeScout, WaypointTaskRemoteMining, JoaT),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidInhabited,
		},
		{
			"owned by us, invalid",
			remoteMiningScenario("Mine", 1, DesignLongRangeScout, WaypointTaskRemoteMining, JoaT),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidInhabited,
		},
		{
			"owned by us, but we can remote mine our own, should skip",
			remoteMiningScenario("Mine", 1, DesignLongRangeScout, WaypointTaskRemoteMining, AR),
			Cargo{},
			PlayerMessageNone,
		},
		{
			"no miners, invalid message",
			remoteMiningScenario("Mine", 0, DesignLongRangeScout, WaypointTaskRemoteMining, JoaT),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidNoMiners,
		},
		{
			"should mine",
			remoteMiningScenario("Mine", 0, DesignPotatoBug, WaypointTaskRemoteMining, JoaT),
			Cargo{10, 10, 10, 0},
			PlayerMessageFleetRemoteMined,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, tt.scenario)
			u.Run((*turnGenerator).fleetRemoteMine)
			if tt.wantMessageType != PlayerMessageNone {
				assert.Len(t, u.Player(1).Messages, 1)
				assert.Len(t, u.Messages(1, tt.wantMessageType), 1)
			} else {
				assert.Empty(t, u.Player(1).Messages)
			}
			assert.Equal(t, tt.wantCargo, u.Planet("Mine").Cargo)
		})
	}
}

func Test_turn_fleetRemoteMineAR(t *testing.T) {
	tests := []struct {
		name            string
		scenario        TestScenario
		wantCargo       Cargo
		wantMessageType PlayerMessageType
	}{
		{
			"no task, do nothing",
			remoteMiningScenario("", 0, DesignLongRangeScout, WaypointTaskNone, AR),
			Cargo{},
			PlayerMessageNone,
		},
		{
			"no planet, invalid message",
			remoteMiningScenario("", 0, DesignLongRangeScout, WaypointTaskRemoteMining, AR),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidDeepSpace,
		},
		{
			"no miners, invalid message",
			remoteMiningScenario("Mine", 1, DesignLongRangeScout, WaypointTaskRemoteMining, AR),
			Cargo{},
			PlayerMessageFleetRemoteMineInvalidNoMiners,
		},
		{
			"owned by us, but we can remote mine our own, should mine",
			remoteMiningScenario("Mine", 1, DesignPotatoBug, WaypointTaskRemoteMining, AR),
			Cargo{10, 10, 10, 0},
			PlayerMessageFleetRemoteMined,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, tt.scenario)
			u.Run((*turnGenerator).fleetRemoteMineAR)
			if tt.wantMessageType != PlayerMessageNone {
				assert.Len(t, u.Player(1).Messages, 1)
				assert.Len(t, u.Messages(1, tt.wantMessageType), 1)
			} else {
				assert.Empty(t, u.Player(1).Messages)
			}
			assert.Equal(t, tt.wantCargo, u.Planet("Mine").Cargo)
		})
	}
}

func Test_turn_fleetLayMines(t *testing.T) {
	s := singleFleetScenario(DesignMiniMineLayer)
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{Task: WaypointTaskLayMinefield, Warp: 5}}
	u := newTestUniverse(t, s)
	game := u.Game

	// run for one year; should have created newminefield
	u.GenerateTurn()

	assert.Equal(t, 1, len(game.Minefields))
	minefield := game.Minefields[0]
	assert.Equal(t, 320, minefield.NumMines)
	assert.Equal(t, math.Sqrt(320), minefield.Radius())
	assert.Equal(t, Vector{0, 0}, minefield.Position)

}

func Test_turn_fleetSweepMines(t *testing.T) {
	s := singleFleetScenario(DesignStalwartDefender)
	s.Players = append(s.Players, ScenarioPlayer{Minefields: []Minefield{{MinefieldType: MinefieldTypeStandard, NumMines: 100}}})
	u := newTestUniverse(t, s)
	game, fleet, minefield := u.Game, u.Fleet("Stalwart Defender #1"), u.Game.Minefields[0]
	rules := &game.Rules
	stats := rules.MinefieldStatsByType[MinefieldTypeStandard]
	stats.MinDecay = 0
	rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

	// sweep mines
	u.GenerateTurn()

	// we should clear out some mines
	assert.Equal(t, 78, minefield.NumMines)
	assert.False(t, minefield.Delete)

	// upgrade a mine sweeper weapon
	fleet.Tokens[0].design.Slots[1].HullComponent = GatlingNeutrinoCannon.Name
	u.Recompute()

	// sweep mines
	u.GenerateTurn()

	// we should clear out some mines
	assert.Equal(t, 0, minefield.NumMines)
	assert.True(t, minefield.Delete)
}

func Test_turn_instaform(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(CA)).WithTechLevels(TechLevel{Propulsion: 1, Biotechnology: 1})
	s.Planets[0].Hab = ScenarioValue(Hab{45, 50, 50})
	s.Planets[0].BaseHab = ScenarioValue(Hab{45, 50, 50})
	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")

	// instaform
	u.GenerateTurn()

	// should terraform 3 grav points
	// TODO: sometimes this fails if we randomly permaform...
	assert.Equal(t, Hab{48, 50, 50}, planet.Hab)
}

func Test_turn_instaformTakenPlanet(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(CA)).WithTechLevels(TechLevel{Propulsion: 1, Biotechnology: 1})
	s.Planets[0].Hab = ScenarioValue(Hab{40, 50, 50})
	s.Planets[0].BaseHab = ScenarioValue(Hab{45, 50, 50})
	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")

	// instaform
	u.GenerateTurn()

	// should terraform 3 grav points
	// TODO: sometimes this fails if we randomly permaform...
	assert.Equal(t, Hab{48, 50, 50}, planet.Hab)
}

func Test_turn_fleetRepair(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Designs = Designs(DesignLongRangeScout, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})
	s.Planets[0].Starbase = "Starbase"
	s.Planets[0].StarbaseDamage = 400
	s.Players[0].Fleets = []ScenarioFleet{{Tokens: []ScenarioShipToken{{Design: "Long Range Scout", QuantityDamaged: 1, Damage: 10}}, Name: "Scout", Fuel: 300}}

	u := newTestUniverse(t, s)
	fleet := u.Game.Fleets[0]
	starbase := u.Planet("Planet 1").Starbase

	// in space with 10 damage

	// repair
	u.GenerateTurn()

	// should repair fleet and starbase
	assert.Equal(t, 9.0, fleet.Tokens[0].Damage)
	assert.Equal(t, 1, fleet.Tokens[0].QuantityDamaged)
	assert.Equal(t, 350.0, starbase.Tokens[0].Damage)
	assert.Equal(t, 1, starbase.Tokens[0].QuantityDamaged)

}

func Test_turn_colonizeAfterTravel(t *testing.T) {
	tests := []struct {
		name       string
		scenario   TestScenario
		population int
		starbase   bool
	}{
		{"normal colonizer", ScenarioColonizerTest(), 2500, false},
		{"AR colonizer", ScenarioColonizerTestAR(), 2400, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, tt.scenario)
			fleet := u.Fleet("Santa Maria #1")
			planet := u.Planet("Planet 2")
			u.TransferByHand(1, fleet.Name, "Planet 1", Cargo{Colonists: 25})
			wp := NewPlanetWaypoint(planet.Position, planet.Num, planet.Name, 5)
			wp.Task = WaypointTaskColonize
			fleet.Waypoints = append(fleet.Waypoints, wp)

			u.GenerateTurn()

			// AR warp dieoff happens before arrival colonization: 3% of 25kT
			// rounds to 1kT lost. The new colony doesn't grow until next turn.
			assert.Equal(t, 1, planet.PlayerNum)
			assert.Equal(t, tt.population, planet.GetPopulation())
			assert.True(t, fleet.Delete)
			assert.Equal(t, tt.starbase, planet.Spec.HasStarbase)
			if tt.starbase {
				assert.Equal(t, "Starter Colony", planet.Spec.StarbaseDesignName)
			}
		})
	}
}

func Test_turn_fleetReproduce(t *testing.T) {
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
		{
			Player:  NewPlayer(1, NewRace().WithPRT(IS)),
			Designs: Designs(DesignSmallFreighter),
			Fleets: []ScenarioFleet{
				{
					Design:    "Small Freighter",
					At:        "Planet 1",
					Cargo:     Cargo{Colonists: 50},
					Waypoints: []ScenarioWaypoint{{To: "Planet 1", Warp: 5}},
				},
			},
		},
		{
			Player:  NewPlayer(1, NewRace().WithPRT(AR)),
			Designs: Designs(DesignGalleon),
			Fleets:  []ScenarioFleet{{Design: "Galleon", Cargo: Cargo{Colonists: 50}, Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
	}, Planets: []ScenarioPlanet{
		{Name: "Planet 1", Owner: 1, Cargo: Cargo{Colonists: 2500}},
		{Name: "Planet 2", Owner: 2, Position: Vector{100, 0}, Cargo: Cargo{Colonists: 2500}},
	}})
	isPlayer, arPlayer := u.Player(1), u.Player(2)
	isFleet, arFleet, isPlanet := u.Fleet("Small Freighter #1"), u.Fleet("Galleon #1"), u.Planet("Planet 1")

	// AR colonists only die off when the fleet made a warp move
	arFleet.warped = true

	// don't generate a full turn, the planet will grow
	u.Run((*turnGenerator).fleetReproduce)

	// IS freighter should have grown; AR freighter should have lost pop slightly
	assert.Equal(t, 53, isFleet.Cargo.Colonists)
	assert.Equal(t, 2500, isPlanet.Cargo.Colonists)
	assert.Equal(t, 48, arFleet.Cargo.Colonists) // 3% of 50 is 1.5, rounded to 2 (49 in base game)

	// fill IS freighter up fully to overflow onto planet;
	// set AR freighter to 10K (we lose 3% or 300)
	isFleet.Cargo.Colonists = isFleet.Spec.CargoCapacity
	arFleet.Cargo.Colonists = 100

	// reproduce again
	u.Run((*turnGenerator).fleetReproduce)

	// IS should have grown on freighter and beamed down to planet
	assert.Equal(t, isFleet.Spec.CargoCapacity, isFleet.Cargo.Colonists)
	assert.Equal(t, 2509, isPlanet.Cargo.Colonists) // 12000 * 0.15 * 0.5 = 900 colonists beamed to planet
	assert.Equal(t, 97, arFleet.Cargo.Colonists)

	// Disable pop growth on both players & check for reproduction again;
	// IS should halt reproduction while AR should continue losing pop
	isPlayer.Race.GrowthRate = 0
	arPlayer.Race.GrowthRate = 0
	u.Run((*turnGenerator).fleetReproduce)
	assert.Equal(t, isFleet.Spec.CargoCapacity, isFleet.Cargo.Colonists)
	assert.Equal(t, 2509, isPlanet.Cargo.Colonists)
	assert.Equal(t, 94, arFleet.Cargo.Colonists)

	// AR colonists don't die off if the fleet didn't move
	arFleet.warped = false
	u.Run((*turnGenerator).fleetReproduce)
	assert.Equal(t, 94, arFleet.Cargo.Colonists)

	// or with 1000 colonists or fewer aboard
	arFleet.warped = true
	arFleet.Cargo.Colonists = 10
	u.Run((*turnGenerator).fleetReproduce)
	assert.Equal(t, 10, arFleet.Cargo.Colonists)

	// a handful of IS colonists is too few to grow every year, but they gain 100 about one year in three
	isPlayer.Race.GrowthRate = 15
	grew := 0
	for range 300 {
		isFleet.Cargo.Colonists = 1
		u.Run((*turnGenerator).fleetReproduce)
		if isFleet.Cargo.Colonists == 2 {
			grew++
		} else {
			assert.Equal(t, 1, isFleet.Cargo.Colonists)
		}
	}
	assert.InDelta(t, 100, grew, 30)
}

func Test_turn_fleetPursuit(t *testing.T) {
	scout := func(name string, position Vector) ScenarioFleet {
		return ScenarioFleet{Name: name, Design: "Long Range Scout", Position: position, Fuel: 300}
	}
	newUniverse := func(t *testing.T, fleets []ScenarioFleet, otherFleets []ScenarioFleet) *testUniverse {
		other := AIPlayer("Player 2")
		other.Designs = Designs(DesignLongRangeScout)
		other.Fleets = otherFleets
		return newTestUniverse(t, TestScenario{
			Players: []ScenarioPlayer{{Designs: Designs(DesignLongRangeScout), Fleets: fleets}, other},
			Planets: []ScenarioPlanet{
				{Name: "Planet 1", Owner: 1, Position: Vector{1000, 1000}, Cargo: Cargo{Colonists: 2500}},
				{Name: "Planet 2", Owner: 2, Position: Vector{-1000, 1000}, Cargo: Cargo{Colonists: 2500}},
			},
			Wormholes: []Wormhole{
				{MapObject: MapObject{Position: Vector{20, 0}}, DestinationNum: 2},
				{MapObject: MapObject{Position: Vector{500, 500}}, DestinationNum: 1},
			},
		})
	}
	moveTo := func(fleet *Fleet, position Vector, warp int) {
		fleet.Waypoints = []Waypoint{NewPositionWaypoint(fleet.Position, 0), NewPositionWaypoint(position, warp)}
	}
	pursue := func(fleet, target *Fleet, warp int) {
		fleet.Waypoints = []Waypoint{
			NewPositionWaypoint(fleet.Position, 0),
			NewFleetWaypoint(target.Position, target.Num, target.PlayerNum, target.Name, warp),
		}
	}

	t.Run("pursuer follows a pursuer to where it ends up", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{-100, 0}), scout("B", Vector{-50, 0}), scout("C", Vector{0, 0})}, nil)
		a, b, c := u.Fleet("A"), u.Fleet("B"), u.Fleet("C")
		pursue(a, b, 9)
		pursue(b, c, 5)
		moveTo(c, Vector{100, 0}, 5)

		u.Run((*turnGenerator).fleetMove)

		// C moves 25ly, B follows it 25ly, and A catches B where B ends up, not where B started
		assert.Equal(t, Vector{25, 0}, c.Position)
		assert.Equal(t, Vector{-25, 0}, b.Position)
		assert.Equal(t, Vector{-25, 0}, a.Position)
	})

	t.Run("caught fleet keeps moving", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{-55, 0}), scout("B", Vector{-50, 0}), scout("C", Vector{0, 0})}, nil)
		a, b, c := u.Fleet("A"), u.Fleet("B"), u.Fleet("C")
		pursue(a, b, 9)
		pursue(b, c, 5)
		moveTo(c, Vector{100, 0}, 5)

		u.Run((*turnGenerator).fleetMove)

		// A catches B in the first pass, but B keeps following C and A keeps following B (2.8)
		assert.Equal(t, Vector{-25, 0}, b.Position)
		assert.Equal(t, Vector{-25, 0}, a.Position)
	})

	t.Run("pursuers move in steps toward a moving target", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{0, 50}), scout("B", Vector{0, 0}), scout("C", Vector{100, 0})}, nil)
		a, b, c := u.Fleet("A"), u.Fleet("B"), u.Fleet("C")
		pursue(a, b, 5)
		pursue(b, c, 9)
		moveTo(c, Vector{100, 100}, 5)

		u.Run((*turnGenerator).fleetMove)

		// B moves 81ly toward C at (100, 25)
		assert.Equal(t, Vector{100, 25}, c.Position)
		assert.Equal(t, Vector{79, 20}, b.Position)
		// A moves 5ly toward B at (0, 0) before B moves, then its other 20ly toward B at (79, 20)
		assert.Equal(t, Vector{19, 39}, a.Position)
	})

	t.Run("fleets pursuing each other close in", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{0, 0}), scout("B", Vector{100, 0})}, nil)
		a, b := u.Fleet("A"), u.Fleet("B")
		pursue(a, b, 5)
		pursue(b, a, 5)

		u.Run((*turnGenerator).fleetMove)

		// each moves 5ly a pass toward the other until their 25ly are used up
		assert.Equal(t, Vector{25, 0}, a.Position)
		assert.Equal(t, Vector{75, 0}, b.Position)
		assert.Len(t, a.Waypoints, 2)
		assert.Len(t, b.Waypoints, 2)
	})

	t.Run("fleets pursuing each other meet", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{0, 0}), scout("B", Vector{20, 0})}, nil)
		a, b := u.Fleet("A"), u.Fleet("B")
		pursue(a, b, 9)
		pursue(b, a, 9)

		u.Run((*turnGenerator).fleetMove)

		// A moves 17ly toward B, B moves the last 3ly to A, and they stop there
		assert.Equal(t, Vector{17, 0}, a.Position)
		assert.Equal(t, Vector{17, 0}, b.Position)
		assert.Len(t, a.Waypoints, 1)
		assert.Len(t, b.Waypoints, 1)
	})

	t.Run("three fleets pursuing in a loop", func(t *testing.T) {
		u := newUniverse(t, []ScenarioFleet{scout("A", Vector{0, 0}), scout("B", Vector{100, 0}), scout("C", Vector{50, 87})}, nil)
		a, b, c := u.Fleet("A"), u.Fleet("B"), u.Fleet("C")
		pursue(a, b, 5)
		pursue(b, c, 5)
		pursue(c, a, 5)

		u.Run((*turnGenerator).fleetMove)

		// everyone uses their whole 25ly move, curving a little as their targets move
		for _, fleet := range []*Fleet{a, b, c} {
			assert.InDelta(t, 25, fleet.Position.DistanceTo(*fleet.PreviousPosition), 1, fleet.Name)
			assert.Len(t, fleet.Waypoints, 2, fleet.Name)
		}
	})

	t.Run("other players lose track through a wormhole", func(t *testing.T) {
		u := newUniverse(t,
			[]ScenarioFleet{scout("Target", Vector{0, 0}), scout("Own Pursuer", Vector{0, -50})},
			[]ScenarioFleet{scout("Enemy Pursuer", Vector{0, 50})},
		)
		target, own, enemy := u.FleetFor(1, "Target"), u.FleetFor(1, "Own Pursuer"), u.FleetFor(2, "Enemy Pursuer")
		wormhole := u.Game.Wormholes[0]
		target.Waypoints = []Waypoint{NewPositionWaypoint(target.Position, 0), NewPositionWaypoint(wormhole.Position, 5)}
		target.Waypoints[1].TargetType = MapObjectTypeWormhole
		target.Waypoints[1].TargetNum = wormhole.Num
		pursue(own, target, 9)
		pursue(enemy, target, 9)

		u.Run((*turnGenerator).fleetMove)

		// the target goes through the wormhole
		assert.Equal(t, Vector{500, 500}, target.Position)
		// the enemy pursuer goes to where it jumped, in space
		assert.Equal(t, wormhole.Position, enemy.Position)
		assert.Equal(t, None, enemy.OrbitingPlanetNum)
		// our own pursuer heads for the far side
		assert.Greater(t, own.Position.X, wormhole.Position.X)
		assert.Greater(t, own.Position.Y, 0)
	})
}

func Test_turn_fleetPursuitRetarget(t *testing.T) {
	scout := func(name string, position Vector, quantity int) ScenarioFleet {
		return ScenarioFleet{Name: name, Design: "Long Range Scout", Position: position, Fuel: 300, Quantity: quantity}
	}
	newUniverse := func(t *testing.T, pursuer ScenarioFleet, enemies ...ScenarioFleet) *testUniverse {
		enemy := AIPlayer("Player 2")
		enemy.Designs = Designs(DesignLongRangeScout, DesignSmallFreighter)
		enemy.Fleets = enemies
		return newTestUniverse(t, TestScenario{
			Players: []ScenarioPlayer{{Designs: Designs(DesignLongRangeScout), Fleets: []ScenarioFleet{pursuer}}, enemy},
			Planets: []ScenarioPlanet{
				// player 1 can see everything near here, and on the far side of the wormhole
				{Name: "Planet 1", Owner: 1, Position: Vector{0, 5}, Scanner: true, Cargo: Cargo{Colonists: 2500}},
				{Name: "Planet 2", Owner: 1, Position: Vector{500, 505}, Scanner: true, Cargo: Cargo{Colonists: 2500}},
			},
			Wormholes: []Wormhole{
				{MapObject: MapObject{Position: Vector{20, 0}}, DestinationNum: 2},
				{MapObject: MapObject{Position: Vector{500, 500}}, DestinationNum: 1},
			},
		})
	}
	// scan at the end of a turn with the intel from the start of the turn cleared
	scan := func(u *testUniverse) {
		for _, player := range u.Game.Players {
			player.clearTransientIntel()
		}
		u.RunE((*turnGenerator).scan)
	}
	pursue := func(fleet, target *Fleet, warp int) {
		fleet.Waypoints = []Waypoint{
			NewPositionWaypoint(fleet.Position, 0),
			NewFleetWaypoint(target.Position, target.Num, target.PlayerNum, target.Name, warp),
		}
	}

	t.Run("pursue the heaviest fleet left where the target went away", func(t *testing.T) {
		u := newUniverse(t, scout("Pursuer", Vector{0, 10}, 1),
			scout("Target", Vector{0, 0}, 1), scout("Heavy", Vector{0, 0}, 3), scout("Light", Vector{0, 0}, 1))
		pursuer, target, heavy := u.FleetFor(1, "Pursuer"), u.FleetFor(2, "Target"), u.FleetFor(2, "Heavy")
		pursue(pursuer, target, 1)
		u.Game.deleteFleet(target) // merged into another fleet

		scan(u)

		assert.Equal(t, heavy.Num, pursuer.Waypoints[1].TargetNum)
		assert.Empty(t, u.Messages(1, PlayerMessageFleetTargetLost))
	})

	t.Run("prefer fleets the battle plan targets", func(t *testing.T) {
		u := newUniverse(t, scout("Pursuer", Vector{0, 10}, 1),
			scout("Target", Vector{0, 0}, 1), scout("Heavy", Vector{0, 0}, 3),
			ScenarioFleet{Name: "Freighter", Design: "Small Freighter", Position: Vector{0, 0}, Fuel: 130})
		pursuer, target, freighter := u.FleetFor(1, "Pursuer"), u.FleetFor(2, "Target"), u.FleetFor(2, "Freighter")
		pursue(pursuer, target, 1)
		player := u.Player(1)
		for i := range player.BattlePlans {
			if player.BattlePlans[i].Num == pursuer.BattlePlanNum {
				player.BattlePlans[i].PrimaryTarget = BattleTargetFreighters
			}
		}
		u.Game.deleteFleet(target)

		scan(u)

		assert.Equal(t, freighter.Num, pursuer.Waypoints[1].TargetNum)
	})

	t.Run("target lost when nothing is left", func(t *testing.T) {
		u := newUniverse(t, scout("Pursuer", Vector{0, 10}, 1), scout("Target", Vector{0, 0}, 1))
		pursuer, target := u.FleetFor(1, "Pursuer"), u.FleetFor(2, "Target")
		pursue(pursuer, target, 1)
		u.Game.deleteFleet(target)

		scan(u)

		assert.Equal(t, MapObjectTypeNone, pursuer.Waypoints[1].TargetType)
		assert.Len(t, u.Messages(1, PlayerMessageFleetTargetLost), 1)
	})

	t.Run("target jumped, pursue the heaviest fleet at the jump point", func(t *testing.T) {
		u := newUniverse(t, scout("Pursuer", Vector{0, 10}, 1), scout("Target", Vector{0, 0}, 1), scout("Guard", Vector{20, 0}, 2))
		pursuer, target, guard := u.FleetFor(1, "Pursuer"), u.FleetFor(2, "Target"), u.FleetFor(2, "Guard")
		wormhole := u.Game.Wormholes[0]
		target.Waypoints = []Waypoint{NewPositionWaypoint(target.Position, 0), NewPositionWaypoint(wormhole.Position, 5)}
		target.Waypoints[1].TargetType = MapObjectTypeWormhole
		target.Waypoints[1].TargetNum = wormhole.Num
		pursue(pursuer, target, 1)

		u.Run((*turnGenerator).fleetMove)
		scan(u)

		assert.Equal(t, Vector{500, 500}, target.Position)
		assert.Equal(t, guard.Num, pursuer.Waypoints[1].TargetNum)
	})

	t.Run("target jumped, resume pursuit if nothing is at the jump point", func(t *testing.T) {
		u := newUniverse(t, scout("Pursuer", Vector{0, 10}, 1), scout("Target", Vector{0, 0}, 1))
		pursuer, target := u.FleetFor(1, "Pursuer"), u.FleetFor(2, "Target")
		wormhole := u.Game.Wormholes[0]
		target.Waypoints = []Waypoint{NewPositionWaypoint(target.Position, 0), NewPositionWaypoint(wormhole.Position, 5)}
		target.Waypoints[1].TargetType = MapObjectTypeWormhole
		target.Waypoints[1].TargetNum = wormhole.Num
		pursue(pursuer, target, 1)

		u.Run((*turnGenerator).fleetMove)
		scan(u)

		assert.Equal(t, target.Num, pursuer.Waypoints[1].TargetNum)
		assert.Equal(t, target.Position, pursuer.Waypoints[1].Position)
	})
}

func Test_turn_fleetFollow(t *testing.T) {
	scout := func(name string, position Vector) ScenarioFleet {
		return ScenarioFleet{Name: name, Design: "Long Range Scout", Position: position, Fuel: 300}
	}
	newUniverse := func(t *testing.T, fleets ...ScenarioFleet) *testUniverse {
		return newTestUniverse(t, TestScenario{
			Players: []ScenarioPlayer{{Designs: Designs(DesignLongRangeScout), Fleets: fleets}},
			Planets: []ScenarioPlanet{{Name: "Planet 1", Owner: 1, Position: Vector{1000, 1000}, Cargo: Cargo{Colonists: 2500}}},
		})
	}
	follow := func(fleet, target *Fleet, task WaypointTask) {
		wp := NewFleetWaypoint(target.Position, target.Num, target.PlayerNum, target.Name, 5)
		wp.Task = task
		fleet.Waypoints = []Waypoint{wp}
	}
	moveTo := func(fleet *Fleet, position Vector) {
		fleet.Waypoints = []Waypoint{NewPositionWaypoint(fleet.Position, 0), NewPositionWaypoint(position, 5)}
	}

	t.Run("follow a fleet one turn", func(t *testing.T) {
		u := newUniverse(t, scout("Follower", Vector{0, 0}), scout("Target", Vector{0, 0}))
		follower, target := u.Fleet("Follower"), u.Fleet("Target")
		follow(follower, target, WaypointTaskTransport)
		moveTo(target, Vector{100, 0})

		u.Run((*turnGenerator).fleetMove)

		assert.Equal(t, Vector{25, 0}, target.Position)
		assert.Equal(t, Vector{25, 0}, follower.Position)
		// the follower waits for new orders
		assert.Len(t, follower.Waypoints, 1)
		assert.Equal(t, WaypointTaskNone, follower.Waypoints[0].Task)
		assert.Equal(t, MapObjectTypeNone, follower.Waypoints[0].TargetType)
		assert.Len(t, u.Messages(1, PlayerMessageFleetFollowedFleet), 1)
	})

	t.Run("follow a follower", func(t *testing.T) {
		u := newUniverse(t, scout("Follower 2", Vector{0, 0}), scout("Follower 1", Vector{0, 0}), scout("Target", Vector{0, 0}))
		follower2, follower1, target := u.Fleet("Follower 2"), u.Fleet("Follower 1"), u.Fleet("Target")
		follow(follower2, follower1, WaypointTaskTransport)
		follow(follower1, target, WaypointTaskMergeWithFleet)
		moveTo(target, Vector{100, 0})

		u.Run((*turnGenerator).fleetMove)

		assert.Equal(t, Vector{25, 0}, follower1.Position)
		assert.Equal(t, Vector{25, 0}, follower2.Position)
	})

	t.Run("target isn't moving", func(t *testing.T) {
		u := newUniverse(t, scout("Follower", Vector{0, 0}), scout("Target", Vector{0, 0}))
		follower, target := u.Fleet("Follower"), u.Fleet("Target")
		follow(follower, target, WaypointTaskTransport)

		u.Run((*turnGenerator).fleetMove)

		// keep our orders with the fleet
		assert.Equal(t, Vector{0, 0}, follower.Position)
		assert.Equal(t, MapObjectTypeFleet, follower.Waypoints[0].TargetType)
		assert.Equal(t, WaypointTaskTransport, follower.Waypoints[0].Task)
		assert.Empty(t, u.Messages(1, PlayerMessageFleetFollowedFleet))
	})

	t.Run("patrol doesn't follow", func(t *testing.T) {
		u := newUniverse(t, scout("Patrol", Vector{0, 0}), scout("Target", Vector{0, 0}))
		patrol, target := u.Fleet("Patrol"), u.Fleet("Target")
		follow(patrol, target, WaypointTaskPatrol)
		moveTo(target, Vector{100, 0})

		u.Run((*turnGenerator).fleetMove)

		assert.Equal(t, Vector{0, 0}, patrol.Position)
		assert.Equal(t, WaypointTaskPatrol, patrol.Waypoints[0].Task)
	})
}

func Test_turn_fleetNotifyIdle(t *testing.T) {
	tests := []struct {
		name        string
		task        WaypointTask
		wantMessage bool
	}{
		{"no task", WaypointTaskNone, true},
		{"merge", WaypointTaskMergeWithFleet, true},
		{"transport", WaypointTaskTransport, false},
		{"colonize", WaypointTaskColonize, false},
		{"remote mining", WaypointTaskRemoteMining, false},
		{"scrap", WaypointTaskScrapFleet, false},
		{"lay mines", WaypointTaskLayMinefield, false},
		{"patrol", WaypointTaskPatrol, false},
		{"transfer", WaypointTaskTransferFleet, false},
		{"route with no route", WaypointTaskRoute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, SingleUnitScenario())
			u.Game.Year = u.Game.Rules.StartingYear + 1
			fleet := u.Fleet("Long Range Scout #1")
			fleet.Age = 1
			fleet.PreviousPosition = &Vector{-10, 0}
			fleet.Waypoints[0].Task = tt.task

			u.Run((*turnGenerator).fleetNotifyIdle)

			assert.Equal(t, tt.wantMessage, len(u.Messages(1, PlayerMessageFleetOrdersComplete)) == 1)
		})
	}
}

func Test_turn_fleetRadiatingEngineDieoff(t *testing.T) {
	s := singleFleetScenario(DesignSmallFreighter)
	s.Players[0].Fleets[0].Cargo = Cargo{Colonists: 50}
	u := newTestUniverse(t, s)
	player, fleet := u.Player(1), u.Fleet("Small Freighter #1")
	design := player.Designs[0]

	// generate turn to simulate die off; should not lose pop
	u.GenerateTurn()

	assert.Equal(t, 50, fleet.Cargo.Colonists)

	// add a radiating hydro ramscoop
	design.Slots[0].HullComponent = RadiatingHydroRamScoop.Name
	u.Recompute()

	// the engines didn't run, no radiation
	u.GenerateTurn()
	assert.Equal(t, 50, fleet.Cargo.Colonists)

	// move the fleet; should lose int((86 - 50) / 2) = 18% of the pop
	fleet.Waypoints = append(fleet.Waypoints, NewPositionWaypoint(Vector{1000, 0}, 5))
	u.GenerateTurn()
	assert.Equal(t, 41, fleet.Cargo.Colonists)

	// make the player a high rad race to prevent radiation damage
	player.Race.HabHigh.Rad = 100
	player.Race.HabLow.Rad = 80 // midpoint: 90mR
	u.Recompute()
	u.GenerateTurn()
	assert.Equal(t, 41, fleet.Cargo.Colonists)

}

func Test_turn_detonateMines(t *testing.T) {
	tests := []struct {
		name     string
		detonate bool
		friendly bool
		design   ShipDesign
		want     ShipToken
	}{
		{"no op", false, false, DesignLongRangeScout, ShipToken{Quantity: 1}},
		{"detonate, destroy ship", true, false, DesignLongRangeScout, ShipToken{Damage: 500}},
		{"detonate, don't destroy mini mine layers", true, true, DesignMiniMineLayer, ShipToken{Quantity: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := TestScenario{
				Players: []ScenarioPlayer{
					{
						Player:     NewPlayer(1, NewRace().WithPRT(SD)),
						Minefields: []Minefield{{MapObject: MapObject{Position: Vector{100, 100}}, MinefieldType: MinefieldTypeStandard, NumMines: 100, MinefieldOrders: MinefieldOrders{Detonate: tt.detonate}}},
					},
				},
			}
			fleetPlayer := 0
			if !tt.friendly {
				s.Players = append(s.Players, ScenarioPlayer{})
				fleetPlayer = 1
			}
			s.Players[fleetPlayer].Designs = Designs(tt.design)
			s.Players[fleetPlayer].Fleets = []ScenarioFleet{{Design: tt.design.Name, Position: Vector{100, 100}, Waypoints: []ScenarioWaypoint{{Warp: 5}}}}
			u := newTestUniverse(t, s)
			fleet := u.Game.Fleets[0]
			u.GenerateTurn()
			if tt.want.Quantity == 0 {
				assert.True(t, fleet.Delete)
				assert.Empty(t, fleet.Tokens)
				return
			}
			token := fleet.Tokens[0]
			assert.Equal(t, tt.want.Quantity, token.Quantity)
			assert.Equal(t, tt.want.Damage, token.Damage)
			assert.Equal(t, tt.want.QuantityDamaged, token.QuantityDamaged)

			// undamaged fleets don't get a minefield hit message
			for _, message := range u.Game.Players[fleetPlayer].Messages {
				assert.NotEqual(t, PlayerMessageFleetMinefieldHit, message.Type)
			}
		})
	}
}

func Test_turn_detonateMinesOverlappingFields(t *testing.T) {
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
		{
			Player: NewPlayer(1, NewRace().WithPRT(SD)),
			Minefields: []Minefield{
				{MinefieldType: MinefieldTypeStandard, NumMines: 100, MinefieldOrders: MinefieldOrders{Detonate: true}},
				{MinefieldType: MinefieldTypeStandard, NumMines: 100, MinefieldOrders: MinefieldOrders{Detonate: true}},
			},
		},
		{
			Designs: Designs(DesignLongRangeScout),
			Fleets:  []ScenarioFleet{{Name: "Scout", Design: DesignLongRangeScout.Name}},
		},
	}})
	fleet := u.Fleet("Scout")

	// The first detonation destroys the scout. The second must not hit it again.
	u.Run((*turnGenerator).detonateMines)

	assert.True(t, fleet.Delete)
	assert.Empty(t, fleet.Tokens)
	for _, player := range u.Game.Players {
		var hits int
		for _, message := range player.Messages {
			if message.Type == PlayerMessageFleetMinefieldHit {
				hits++
			}
		}
		assert.Equal(t, 1, hits, "player %d should receive one hit message", player.Num)
	}
	for _, minefield := range u.Game.Minefields {
		assert.Equal(t, 75, minefield.NumMines)
	}
}

func Test_turn_detonateMinesCargoCapacity(t *testing.T) {
	tests := []struct {
		name         string
		destroyAll   bool
		wantShips    int
		wantFraction float64
	}{
		{"one freighter destroyed", false, 1, 0.5},
		{"both freighters destroyed", true, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			damaged, undamaged := DesignTeamster, DesignTeamster
			damaged.Name, undamaged.Name = "Damaged freighter", "Undamaged freighter"
			u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
				{
					Player: NewPlayer(1, NewRace().WithPRT(SD)),
					Minefields: []Minefield{{MinefieldType: MinefieldTypeStandard, NumMines: 100,
						MinefieldOrders: MinefieldOrders{Detonate: true}}},
				},
				{
					Designs: Designs(damaged, undamaged),
					Fleets: []ScenarioFleet{{Name: "Freighters", Tokens: []ScenarioShipToken{
						{Design: damaged.Name, Quantity: 1}, {Design: undamaged.Name, Quantity: 1},
					}}},
				},
			}})
			fleet := u.Fleet("Freighters")
			capacity, fuelCapacity := fleet.Spec.CargoCapacity, fleet.Spec.FuelCapacity
			fleet.Cargo = Cargo{Ironium: capacity - 20, Colonists: 20}
			fleet.Fuel = fuelCapacity
			cargo := fleet.Cargo
			fleet.Tokens[0].Damage = float64(fleet.Tokens[0].design.Spec.Armor - 1)
			fleet.Tokens[0].QuantityDamaged = 1
			if tt.destroyAll {
				fleet.Tokens[1].Damage = float64(fleet.Tokens[1].design.Spec.Armor - 1)
				fleet.Tokens[1].QuantityDamaged = 1
			}
			stats := u.Game.Rules.MinefieldStatsByType[MinefieldTypeStandard]
			stats.MinDamagePerFleet, stats.MinDamagePerFleetRS = 0, 0
			stats.DamagePerEngine, stats.DamagePerEngineRS = 50, 50
			u.Game.Rules.MinefieldStatsByType[MinefieldTypeStandard] = stats

			u.Run((*turnGenerator).detonateMines)

			assert.Equal(t, tt.destroyAll, fleet.Delete)
			assert.Len(t, fleet.Tokens, tt.wantShips)
			assert.Equal(t, int(float64(capacity)*tt.wantFraction), fleet.Spec.CargoCapacity)
			assert.Equal(t, cargo.Multiply(tt.wantFraction), fleet.Cargo)
			assert.Equal(t, int(float64(fuelCapacity)*tt.wantFraction), fleet.Fuel)
			require.Len(t, u.Game.Salvages, 1)
			lostCargo := cargo.Subtract(fleet.Cargo)
			assert.Equal(t, Cargo{Ironium: lostCargo.Ironium}, u.Game.Salvages[0].Cargo)
		})
	}
}

func Test_turn_fleetTransportLocation(t *testing.T) {
	tests := []struct {
		name         string
		position     Vector
		load         bool
		wantTransfer int
	}{
		{"unload at same location", Vector{}, false, 5},
		{"unload at different location", Vector{100, 0}, false, 0},
		{"load at same location", Vector{}, true, -5},
		{"load at different location", Vector{100, 0}, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{{
				Designs: Designs(DesignTeamster),
				Fleets: []ScenarioFleet{
					{Name: "Source", Design: DesignTeamster.Name},
					{Name: "Destination", Design: DesignTeamster.Name, Position: tt.position},
				},
			}}})
			source, dest := u.Fleet("Source"), u.Fleet("Destination")
			source.Cargo, dest.Cargo = Cargo{Ironium: 10}, Cargo{Ironium: 10}
			source.Fuel, dest.Fuel = 10, 10
			wp := &source.Waypoints[0]
			wp.Task = WaypointTaskTransport
			wp.TargetType, wp.TargetNum, wp.TargetPlayerNum = MapObjectTypeFleet, dest.Num, dest.PlayerNum
			action := TransportActionUnloadAmount
			if tt.load {
				action = TransportActionLoadAmount
			}
			wp.TransportTasks.Ironium = WaypointTransportTask{Action: action, Amount: 5}
			wp.TransportTasks.Fuel = WaypointTransportTask{Action: action, Amount: 5}
			u.Run((*turnGenerator).fleetUnload)
			u.Run((*turnGenerator).fleetLoad)
			assert.Equal(t, 10-tt.wantTransfer, source.Cargo.Ironium)
			assert.Equal(t, 10+tt.wantTransfer, dest.Cargo.Ironium)
			assert.Equal(t, 10-tt.wantTransfer, source.Fuel)
			assert.Equal(t, 10+tt.wantTransfer, dest.Fuel)
			if tt.wantTransfer == 0 {
				// the player is told, and the fleet gives up on the task
				assert.Len(t, u.Messages(1, PlayerMessageFleetTargetLost), 1)
				assert.Equal(t, WaypointTaskNone, wp.Task)
			}
		})
	}
}

func Test_turn_testPacketMoveHitPlanet(t *testing.T) {
	s := SingleUnitScenario()
	s.Players = append(s.Players, ScenarioPlayer{
		MineralPackets: []ScenarioMineralPacket{{To: "Planet 1", Position: Vector{25, 0}, WarpSpeed: 7, SafeWarpSpeed: 7, Cargo: Cargo{Ironium: 10}}},
	})

	u := newTestUniverse(t, s)
	player, planet := u.Player(1), u.Planet("Planet 1")

	// move packet, wipe out planet
	u.GenerateTurn()

	// packet hits, but planet survives and the host recovers about 1/9th of the cargo
	assert.NotEqual(t, 0, planet.exactPopulation())
	assert.Equal(t, player.Num, planet.PlayerNum)
	assert.Equal(t, 10*111/1000, planet.Cargo.Ironium)
}

func Test_turn_testPacketMoveDeleteStarbase(t *testing.T) {
	s := SingleUnitScenario()
	s.Players = append(s.Players, ScenarioPlayer{
		MineralPackets: []ScenarioMineralPacket{{To: "Planet 1", Position: Vector{25, 0}, WarpSpeed: 13, SafeWarpSpeed: 13, Cargo: Cargo{Ironium: 1000}}},
	})
	s.Planets[0].Starbase = "Starbase"
	s.Players[0].Designs = append(s.Players[0].Designs, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})

	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")
	starbase := planet.Starbase

	// move packet, wipe out planet
	u.GenerateTurn()

	// no pop, no starbase
	assert.Equal(t, 0, planet.exactPopulation())
	assert.Equal(t, None, planet.PlayerNum)
	assert.Equal(t, true, starbase.Delete)
	assert.Nil(t, nil, planet.Starbase)

}

func Test_turn_planetGrowDieOffDeleteStarbase(t *testing.T) {
	s := SingleUnitScenario()
	s.Planets[0].Starbase = "Starbase"
	s.Planets[0].Cargo = Cargo{} // no colonists left, so the planet dies off when it grows
	s.Players[0].Designs = append(s.Players[0].Designs, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})

	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")
	starbase := planet.Starbase

	u.GenerateTurn()

	// no pop, no starbase
	assert.Equal(t, None, planet.PlayerNum)
	assert.Equal(t, true, starbase.Delete)
	assert.Nil(t, planet.Starbase)

	// the starbase stays gone when the next turn loads the universe
	u.GenerateTurn()
	assert.Nil(t, planet.Starbase)
	assert.Empty(t, u.Game.Starbases)
}

func Test_universe_buildMapsDeleteOrphanedStarbase(t *testing.T) {
	s := SingleUnitScenario()
	s.Planets[0].Starbase = "Starbase"
	s.Players[0].Designs = append(s.Players[0].Designs, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})

	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")
	starbase := planet.Starbase

	// a planet that died off with its starbase left behind
	planet.emptyPlanet()

	u.Game.buildMaps(u.Game.Players)

	assert.Equal(t, true, starbase.Delete)
	assert.Nil(t, planet.Starbase)
	assert.NotContains(t, u.Game.getMapObjectsAtPosition(planet.Position), starbase)
}

func Test_turn_decayPackets(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].MineralPackets = []ScenarioMineralPacket{
		{Name: "Safe", To: "Planet 1", Position: Vector{200, 0}, WarpSpeed: 5, SafeWarpSpeed: 5, Cargo: Cargo{100, 100, 100, 0}},
		{
			Name:          "Too fast",
			To:            "Planet 1",
			Position:      Vector{0, 200},
			WarpSpeed:     10,
			SafeWarpSpeed: 7,
			Cargo:         Cargo{500, 500, 500, 0},
		},
		{Name: "New", To: "Planet 1", Position: Vector{200, 0}, WarpSpeed: 8, SafeWarpSpeed: 5, Cargo: Cargo{100, 100, 100, 0}},
	}
	u := newTestUniverse(t, s)
	packetSafe, packetTooFast, packetNewlyBuilt := u.Game.MineralPackets[0], u.Game.MineralPackets[1], u.Game.MineralPackets[2]
	packetNewlyBuilt.builtThisTurn = true

	// move and decay
	u.Run(func(turn *turnGenerator) { turn.packetMove(false) })
	u.Run(func(turn *turnGenerator) { turn.packetMove(true) })
	u.Run(func(turn *turnGenerator) { turn.decayPackets(false) })
	u.Run(func(turn *turnGenerator) { turn.decayPackets(true) })

	// no decay, 50% decay, and half of 50% decay for a newly built overfast packet
	assert.Equal(t, packetSafe.Cargo, Cargo{100, 100, 100, 0})
	assert.Equal(t, packetTooFast.Cargo, Cargo{250, 250, 250, 0})
	assert.Equal(t, packetNewlyBuilt.Cargo, Cargo{75, 75, 75, 0})
}

func Test_turn_randomCometStrikeOwnedPlanet(t *testing.T) {
	s := SingleUnitScenario()

	u := newTestUniverse(t, s)
	game, planet := u.Game, u.Planet("Planet 1")
	game.Year += game.Rules.RandomCometMinYear + game.Rules.RandomCometMinYearPlayerWorld

	startingPop := planet.exactPopulation()
	startingIronium := planet.Cargo.Ironium
	// strike planet
	u.Game.Rules.random = newFloat64Random(0) // 100% chance to strike planet
	u.Run((*turnGenerator).randomCometStrike)

	// comet hits, pop killed, minerals added
	assert.NotEqual(t, startingPop, planet.exactPopulation())
	assert.Greater(t, planet.Cargo.Ironium, startingIronium)

}

func Test_turn_randomCometStrikeOwnedPlanetAR(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(AR))

	u := newTestUniverse(t, s)
	game, planet := u.Game, u.Planet("Planet 1")
	game.Year += game.Rules.RandomCometMinYear + game.Rules.RandomCometMinYearPlayerWorld

	startingPop := planet.exactPopulation()
	startingIronium := planet.Cargo.Ironium
	// strike planet
	u.Game.Rules.random = newFloat64Random(0) // 100% chance to strike planet
	u.Run((*turnGenerator).randomCometStrike)

	// comet hits, pop not killed, minerals added
	assert.Equal(t, startingPop, planet.exactPopulation())
	assert.Greater(t, planet.Cargo.Ironium, startingIronium)
}

func Test_turn_randomMineralDeposit(t *testing.T) {
	tests := []struct {
		name                     string
		randomEvents             bool
		yearsAfterStart          int
		chance                   float64
		startingConcentration    int
		wantConcentration        int
		wantMessage              bool
		wantMessageConcIncreased int
	}{
		{name: "deposit increases concentration", randomEvents: true, yearsAfterStart: 10, chance: 0, startingConcentration: 50, wantConcentration: 62, wantMessage: true, wantMessageConcIncreased: 12},
		{name: "concentrated minerals don't increase", randomEvents: true, yearsAfterStart: 10, chance: 0, startingConcentration: 180, wantConcentration: 180, wantMessage: true},
		{name: "no deposits before min year", randomEvents: true, yearsAfterStart: 9, chance: 0, startingConcentration: 50, wantConcentration: 50},
		{name: "no deposit when the roll fails", randomEvents: true, yearsAfterStart: 10, chance: .99, startingConcentration: 50, wantConcentration: 50},
		{name: "no deposits without random events", randomEvents: false, yearsAfterStart: 10, chance: 0, startingConcentration: 50, wantConcentration: 50},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, SingleUnitScenario())
			game, planet, player := u.Game, u.Planet("Planet 1"), u.Player(1)
			game.RandomEvents = tt.randomEvents
			game.Size = SizeTiny
			game.Year = game.Rules.StartingYear + tt.yearsAfterStart
			planet.MineralConcentration.Boranium = tt.startingConcentration
			player.Messages = nil

			// roll for a deposit, pick the first planet, boranium, and a 7 + 5 concentration bonus
			game.Rules.random = newFloat64Random(tt.chance).addInts(0, 1, 7)
			u.Run((*turnGenerator).randomMineralDeposit)

			assert.Equal(t, tt.wantConcentration, planet.MineralConcentration.Boranium)
			if tt.wantMessage {
				if assert.Len(t, player.Messages, 1) {
					assert.Equal(t, PlayerMessagePlanetRandomMineralDeposit, player.Messages[0].Type)
					assert.Equal(t, "Boranium", player.Messages[0].Spec.Name)
					assert.Equal(t, tt.wantMessageConcIncreased, player.Messages[0].Spec.Amount)
				}
			} else {
				assert.Empty(t, player.Messages)
			}
		})
	}
}

func Test_turn_fleetPatrol(t *testing.T) {
	s := singleFleetScenario(DesignStalwartDefender)
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{Warp: 5, Task: WaypointTaskPatrol, PatrolRange: 50}}
	s.Players = append(s.Players, ScenarioPlayer{
		Designs: Designs(DesignLongRangeScout),
		Fleets: []ScenarioFleet{
			{
				Name:      "Distant scout",
				Design:    "Long Range Scout",
				Position:  Vector{60, 0},
				Waypoints: []ScenarioWaypoint{{Position: Vector{60, 0}, Warp: 5}},
			},
			{
				Name:      "Close scout",
				Design:    "Long Range Scout",
				Position:  Vector{100, 0},
				Waypoints: []ScenarioWaypoint{{Position: Vector{100, 0}, Warp: 5}},
			},
		},
	})
	u := newTestUniverse(t, s)
	fleet, enemyFleet1, enemyFleet2 := u.Fleet("Stalwart Defender #1"), u.Fleet("Distant scout"), u.Fleet("Close scout")

	// no patrol target
	u.GenerateTurn()

	// should not attack
	assert.Equal(t, 1, len(fleet.Waypoints))

	// make a second enemy fleet closer
	enemyFleet2.Position = Vector{30, 0}

	// move first fleet within range as well
	enemyFleet1.Position = Vector{50, 0}

	// generate
	u.GenerateTurn()

	// should attack fleet 2
	assert.Equal(t, len(fleet.Waypoints), 2)
	assert.Equal(t, MapObjectTypeFleet, fleet.Waypoints[1].TargetType)
	assert.Equal(t, enemyFleet2.PlayerNum, fleet.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, enemyFleet2.Num, fleet.Waypoints[1].TargetNum)
	assert.Equal(t, 6, fleet.Waypoints[1].WarpSpeed)

}

func Test_turn_fleetRemoteTerraform(t *testing.T) {
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
		{
			Player:    NewPlayer(1, NewRace().WithLRT(TT)),
			Relations: []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationNeutral}, {Relation: PlayerRelationFriend}},
			Designs:   Designs(DesignRemoteTerraformer),
			Fleets: []ScenarioFleet{
				{Name: "Enemy terraformer", Design: "Remote Terraformer", At: "Planet 1", Waypoints: []ScenarioWaypoint{{Warp: 5}}},
				{Name: "Friendly terraformer", Design: "Remote Terraformer", At: "Planet 2", Waypoints: []ScenarioWaypoint{{Warp: 5}}},
				{Name: "Gifted terraformer", Design: "Remote Terraformer", At: "Planet 3", Waypoints: []ScenarioWaypoint{{To: "Planet 3", Warp: 5, Task: WaypointTaskTransferFleet, TransferToPlayer: 3}}},
			},
		},
		{
			Relations: []PlayerRelationship{{Relation: PlayerRelationNeutral}, {Relation: PlayerRelationFriend}, {Relation: PlayerRelationNeutral}},
		},
		{
			Player:    NewPlayer(1, NewRace()).WithTechLevels(TechLevel{Propulsion: 1, Biotechnology: 1}),
			Relations: []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationNeutral}, {Relation: PlayerRelationFriend}},
		},
	}, Planets: []ScenarioPlanet{
		{Name: "Planet 1", Owner: 2, Cargo: Cargo{Colonists: 2500}},
		{Name: "Planet 2", Owner: 3, Hab: ScenarioValue(Hab{48, 50, 50}), Cargo: Cargo{Colonists: 2500}},
		{Name: "Planet 3", Owner: 3, Hab: ScenarioValue(Hab{48, 50, 50}), Cargo: Cargo{Colonists: 2500}},
	}})
	planet1, planet2, planet3 := u.Planet("Planet 1"), u.Planet("Planet 2"), u.Planet("Planet 3")
	// A gift retains the donor's terraformer specs even with the recipient's lower tech.
	u.Run((*turnGenerator).fleetTransferOwner)

	u.GenerateTurn()

	// should deterraform planet1 2 points
	assert.Equal(t, Hab{52, 50, 50}, planet1.Hab)

	// should terraform planet2 2 points
	assert.Equal(t, Hab{50, 50, 50}, planet2.Hab)

	// should terraform planet3 2 points
	assert.Equal(t, Hab{50, 50, 50}, planet3.Hab)

	// Both foreign owners receive a single report per fleet; our own world
	// receives one report, rather than duplicate sender/recipient reports.
	assert.Len(t, u.Messages(1, PlayerMessagePlanetRemoteTerraform), 2)
	assert.Len(t, u.Messages(2, PlayerMessagePlanetRemoteTerraform), 1)
	assert.Len(t, u.Messages(3, PlayerMessagePlanetRemoteTerraform), 2)
	enemyReport := u.Messages(2, PlayerMessagePlanetRemoteTerraform)[0]
	assert.Equal(t, planet1.Num, enemyReport.TargetNum)
	assert.Equal(t, 1, enemyReport.Spec.SourcePlayerNum)
	assert.Equal(t, 100, enemyReport.Spec.PrevAmount)
	assert.Equal(t, 99, enemyReport.Spec.Amount)
	assert.Equal(t, -1, enemyReport.Spec.Amount2)
	assert.Equal(t, Hab{Grav: 2}, enemyReport.Spec.TerraformAmount)
	assert.NotEqual(t, "Enemy terraformer", enemyReport.Spec.TargetName)

	// Optimal planets and neutral relationships produce no notification.
	for _, player := range u.Game.Players {
		player.Messages = nil
	}
	u.Player(1).Relations[1].Relation = PlayerRelationNeutral
	u.Fleet("Enemy terraformer").battlePlan.AttackWho = BattleAttackWhoEnemies
	u.Run((*turnGenerator).fleetRemoteTerraform)
	for _, player := range u.Game.Players {
		assert.Empty(t, u.Messages(player.Num, PlayerMessagePlanetRemoteTerraform))
	}
}

func Test_turn_fleetRefuel(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Designs = Designs(DesignLongRangeScout, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})
	s.Planets[0].Starbase = "Starbase"
	s.Planets[0].StarbaseDamage = 100
	s.Players[0].Fleets[0].EmptyFuel = true
	s.Players[0].Fleets[0].Fuel = 0

	u := newTestUniverse(t, s)
	fleet := u.Game.Fleets[0]

	// Refuel the empty tank at the starbase.
	u.GenerateTurn()

	// should refuel at starbase
	assert.Equal(t, fleet.Spec.FuelCapacity, fleet.Fuel)

}

func Test_turn_playerResearch(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace())
	s.Players[0].Player.Researching = Energy
	s.Players[0].Player.ResearchAmount = 100
	s.Players[0].Player.NextResearchField = NextResearchFieldEnergy
	s.Planets[0].Cargo = Cargo{Colonists: 5000}
	s.Planets[0].Factories = 500
	u := newTestUniverse(t, s)
	player := u.Player(1)

	// let's go!!
	u.GenerateTurn()

	// costs go up per level so
	// 1. 50,
	// 2. 80 + 10,
	// 3. 130 + 20,
	// 4. 210 + 30,
	// 5. 340 + 40 (910 resources for level 5)
	// 6. 550 (we'll bleed over 90, leaving 360 for this next level)

	assert.Equal(t, TechLevel{Energy: 5}, player.TechLevels, "should have raised 5 energy levels")
	assert.Equal(t, TechLevel{Energy: 90}, player.TechLevelsSpent, "should leave 90 spent on energy level 6")
	assert.Equal(t, 1000, player.ResearchSpentLastYear, " spent 1000 on research last year")
	assert.True(t, len(player.TechsJustGained) > 0)
}

func Test_turn_buildStarbase(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Designs = Designs(DesignLongRangeScout, ShipDesign{Name: "Sad empty base", Hull: SpaceStation.Name}, ShipDesign{
		Name: "LASER BASE!!!!!!",
		Hull: SpaceStation.Name,
		Slots: []ShipDesignSlot{
			{HullComponent: Laser.Name, HullSlotIndex: 2, Quantity: 1},
			{HullComponent: Superlatanium.Name, HullSlotIndex: 4, Quantity: 1},
		},
	})
	s.Planets[0].Cargo = Cargo{1000, 1000, 1000, 10000}
	s.Planets[0].Factories = 1000
	s.Planets[0].ProductionQueue = []ScenarioProductionQueueItem{{Type: QueueItemTypeStarbase, Quantity: 1, Design: "Sad empty base"}}
	u := newTestUniverse(t, s)
	game, player, planet := u.Game, u.Player(1), u.Planet("Planet 1")
	game.Rules.RepairRates[RepairRateStarbase] = 0
	emptyBaseDesign, starbaseDesignUpgrade := player.Designs[1], player.Designs[2]

	// should have no starbase
	assert.Nil(t, planet.Starbase)
	assert.Equal(t, 0, len(game.Starbases))

	// generate a turn to build the starbase
	u.GenerateTurn()

	emptyBaseDesign.Spec.NumBuilt++ // increment numBuilt so json doesn't error

	// should have the old base on the planet
	assert.NotNil(t, planet.Starbase)
	assert.Equal(t, 1, len(game.Starbases))
	test.CompareAsJSON(t, planet.Starbase.Tokens[0].design, emptyBaseDesign)

	// give new base 90% damage
	planet.Starbase.Tokens[0].Damage = 450

	// upgrade the starbase with A LASER!
	// Also some superlat to check armor dmg stats
	planet.ProductionQueue = append(planet.ProductionQueue, ProductionQueueItem{
		Type:      QueueItemTypeStarbase,
		Quantity:  1,
		DesignNum: starbaseDesignUpgrade.Num,
	})

	// generate a turn to upgrade the starbase
	u.GenerateTurn()

	starbaseDesignUpgrade.Spec.NumBuilt++

	// should have an upgraded starbase at the planet,
	// with the other base marked for deletion
	// New base inherits 90% damage from the original due to no repairs
	assert.Equal(t, 2, len(game.Starbases))
	test.CompareAsJSON(t, planet.Starbase.Tokens[0].design, starbaseDesignUpgrade)
	assert.InDelta(t, 0.9, planet.Starbase.Tokens[0].Damage/
		float64(planet.Starbase.Tokens[0].design.Spec.Armor), 0.005)
	assert.True(t, game.Starbases[0].Delete)
	assert.False(t, game.Starbases[1].Delete)

	// give player RS and swap back to the old base
	player.Race = *player.Race.WithLRT(RS)
	planet.Starbase.Tokens[0].Damage = 1125 // 90% of our new 1250 max dp

	planet.ProductionQueue = append(planet.ProductionQueue, ProductionQueueItem{Type: QueueItemTypeStarbase, Quantity: 1, DesignNum: emptyBaseDesign.Num})

	u.GenerateTurn()

	// should have the old base again, with the laser base marked for deletion
	// still has roughly 90% damage
	// the first base was removed before this turn, like the server does on save
	assert.Equal(t, 2, len(game.Starbases))
	test.CompareAsJSON(t, planet.Starbase.Tokens[0].design, emptyBaseDesign)
	assert.InDelta(t, 0.9, planet.Starbase.Tokens[0].Damage/
		float64(planet.Starbase.Tokens[0].design.Spec.Armor), 0.005)
	assert.True(t, game.Starbases[0].Delete)
	assert.False(t, game.Starbases[1].Delete)

}

func Test_turn_fleetTransferOwner(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPluralName("Rabbitoids"))
	s.Players[1].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationNeutral}}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1", Task: WaypointTaskTransferFleet, TransferToPlayer: 2}}
	u := newTestUniverse(t, s)
	player1, player2, fleet := u.Player(1), u.Player(2), u.FleetFor(1, "Long Range Scout #1")

	// transfer
	u.GenerateTurn()

	// should have transferred the fleet, updated the name and the design
	assert.Equal(t, player2.Num, fleet.PlayerNum)
	assert.Equal(t, "Rabbitoids Long Range Scout #2", fleet.Name)
	assert.Equal(t, player1.Num, fleet.Tokens[0].design.OriginalPlayerNum)
	assert.Equal(t, "Rabbitoids Long Range Scout", fleet.Tokens[0].design.Name)
	assert.Equal(t, 2, len(player2.Designs))
	assert.Equal(t, 1, len(fleet.Waypoints))
	assert.Equal(t, None, fleet.Waypoints[0].TransferToPlayer)
	assert.Equal(t, WaypointTaskNone, fleet.Waypoints[0].Task)

}

// Designs keep count of the ships a player was given, and ships given back go back to their original design.
func Test_turn_fleetTransferOwner_designs(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPluralName("Rabbitoids"))
	s.Players[0].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationFriend}}
	s.Players[1].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationFriend}}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1", Task: WaypointTaskTransferFleet, TransferToPlayer: 2}}
	u := newTestUniverse(t, s)
	player1, player2, fleet := u.Player(1), u.Player(2), u.FleetFor(1, "Long Range Scout #1")
	original := fleet.Tokens[0].design
	player1Designs, player2Designs := len(player1.Designs), len(player2.Designs)
	originalBuilt := original.Spec.NumBuilt

	// give the scout away
	u.GenerateTurn()
	given := fleet.Tokens[0].design
	assert.Equal(t, player2.Num, fleet.PlayerNum)
	assert.Equal(t, "Rabbitoids Long Range Scout", given.Name)
	assert.Equal(t, 1, given.Spec.NumBuilt)
	assert.Equal(t, 1, given.Spec.NumInstances)
	assert.Equal(t, 0, original.Spec.NumInstances)
	assert.Equal(t, originalBuilt, original.Spec.NumBuilt)
	assert.Len(t, player2.Designs, player2Designs+1)

	// and get it back, as our own design
	fleet.Waypoints[0].Task = WaypointTaskTransferFleet
	fleet.Waypoints[0].TransferToPlayer = 1
	u.GenerateTurn()
	assert.Equal(t, player1.Num, fleet.PlayerNum)
	assert.Same(t, original, fleet.Tokens[0].design)
	assert.Len(t, player1.Designs, player1Designs)
	assert.Equal(t, 1, original.Spec.NumInstances)
	assert.Equal(t, originalBuilt, original.Spec.NumBuilt)
	assert.Equal(t, 0, given.Spec.NumInstances)
	assert.Equal(t, 1, given.Spec.NumBuilt)

	// giving it away again reuses the design the other player already has
	fleet.Waypoints[0].Task = WaypointTaskTransferFleet
	fleet.Waypoints[0].TransferToPlayer = 2
	u.GenerateTurn()
	assert.Same(t, given, fleet.Tokens[0].design)
	assert.Len(t, player2.Designs, player2Designs+1)
	assert.Equal(t, 2, given.Spec.NumBuilt)
	assert.Equal(t, 1, given.Spec.NumInstances)
}

func Test_turn_fleetBattle(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationEnemy}}
	s.Players[1].Relations = []PlayerRelationship{{Relation: PlayerRelationEnemy}, {Relation: PlayerRelationFriend}}
	s.Players[1].Player.Race.PluralName = "Attackers"
	s.Players[1].Designs = Designs(DesignStalwartDefender)
	s.Players[0].Fleets = []ScenarioFleet{
		{
			Name:      "Scout",
			Design:    "Long Range Scout",
			Position:  Vector{100, 100},
			Waypoints: []ScenarioWaypoint{{Position: Vector{100, 100}, Warp: 5}},
		},
	}
	s.Players[1].Fleets = []ScenarioFleet{
		{
			Name:      "Destroyer",
			Design:    "Stalwart Defender",
			Position:  Vector{100, 100},
			Waypoints: []ScenarioWaypoint{{Position: Vector{100, 100}, Warp: 5}},
		},
	}
	u := newTestUniverse(t, s)
	game, player1, player2 := u.Game, u.Player(1), u.Player(2)
	fleet1 := u.Fleet("Scout")
	design1, design2 := player1.Designs[0], player2.Designs[0]

	// make sure our battle is always uses the same random seed
	u.Run((*turnGenerator).fleetBattle)

	// should have a battle record
	assert.Equal(t, 1, len(player1.BattleRecords))
	assert.Equal(t, 1, len(player2.BattleRecords))

	// ensure players were discovered
	assert.Equal(t, player1.Race.PluralName, player2.Intels.PlayerIntels[0].RacePluralName)
	assert.Equal(t, player2.Race.PluralName, player1.Intels.PlayerIntels[1].RacePluralName)

	// ensure designs were discovered
	assert.Equal(t, 1, len(player1.ShipDesignIntels))
	assert.Equal(t, design2.Slots, player1.ShipDesignIntels[0].Slots)
	assert.Equal(t, 1, len(player2.ShipDesignIntels))
	assert.Equal(t, design1.Slots, player2.ShipDesignIntels[0].Slots)

	// scout was destroyed, salvage created
	assert.Equal(t, true, fleet1.Delete)
	assert.Equal(t, 1, len(game.Salvages))
}

func Test_turn_fleetBattle3Players(t *testing.T) {
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
		{
			Player:    NewPlayer(1, NewRace().WithPluralName("Player1s")),
			Relations: []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationEnemy}, {Relation: PlayerRelationEnemy}},
			Designs:   Designs(DesignLongRangeScout),
			Fleets:    []ScenarioFleet{{Name: "Scout 1", Design: "Long Range Scout", Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
		{
			Player:    NewPlayer(1, NewRace().WithPluralName("Player2s")),
			Relations: []PlayerRelationship{{Relation: PlayerRelationEnemy}, {Relation: PlayerRelationFriend}, {Relation: PlayerRelationEnemy}},
			Designs:   Designs(DesignLongRangeScout),
			Fleets:    []ScenarioFleet{{Name: "Scout 2", Design: "Long Range Scout", Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
		{
			Player:    NewPlayer(1, NewRace().WithPluralName("Player3s")),
			Relations: []PlayerRelationship{{Relation: PlayerRelationEnemy}, {Relation: PlayerRelationEnemy}, {Relation: PlayerRelationFriend}},
			Designs:   Designs(DesignStalwartDefender),
			Fleets:    []ScenarioFleet{{Name: "Warships", Design: "Stalwart Defender", Quantity: 5, Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
	}})
	player1, player2, player3 := u.Player(1), u.Player(2), u.Player(3)
	fleet2 := u.Fleet("Scout 2")
	fg := u.Game

	// make sure our battle is always uses the same random seed
	u.Run((*turnGenerator).fleetBattle)

	// should have a battle record
	assert.Equal(t, 1, len(player1.BattleRecords))
	assert.Equal(t, 1, len(player2.BattleRecords))
	assert.Equal(t, 1, len(player3.BattleRecords))

	// ensure players were discovered
	assert.Equal(t, player1.Race.PluralName, player2.Intels.PlayerIntels[0].RacePluralName)
	assert.Equal(t, player1.Race.PluralName, player3.Intels.PlayerIntels[0].RacePluralName)
	assert.Equal(t, player2.Race.PluralName, player1.Intels.PlayerIntels[1].RacePluralName)
	assert.Equal(t, player2.Race.PluralName, player3.Intels.PlayerIntels[1].RacePluralName)
	assert.Equal(t, player3.Race.PluralName, player1.Intels.PlayerIntels[2].RacePluralName)
	assert.Equal(t, player3.Race.PluralName, player2.Intels.PlayerIntels[2].RacePluralName)

	// ensure designs were discovered
	assert.Equal(t, 2, len(player1.ShipDesignIntels))
	assert.True(t, len(player1.ShipDesignIntels[0].Slots) > 0)
	assert.True(t, len(player1.ShipDesignIntels[1].Slots) > 0)
	assert.Equal(t, 2, len(player2.ShipDesignIntels))
	assert.True(t, len(player2.ShipDesignIntels[0].Slots) > 0)
	assert.True(t, len(player2.ShipDesignIntels[1].Slots) > 0)
	assert.Equal(t, 2, len(player3.ShipDesignIntels))
	assert.True(t, len(player3.ShipDesignIntels[0].Slots) > 0)
	assert.True(t, len(player3.ShipDesignIntels[1].Slots) > 0)

	// scout was destroyed, salvage created
	assert.Equal(t, true, fleet2.Delete)
	assert.Equal(t, 1, len(fg.Salvages))
}

// An ally who wasn't at a battle gets one report of it, even if several of their allies fought in it.
func Test_turn_fleetBattleSharedOnce(t *testing.T) {
	friend := PlayerRelationship{Relation: PlayerRelationFriend, ShareMap: true}
	enemy := PlayerRelationship{Relation: PlayerRelationEnemy}
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{
		{
			Relations: []PlayerRelationship{friend, friend, enemy, friend},
			Designs:   Designs(DesignStalwartDefender),
			Fleets:    []ScenarioFleet{{Name: "Warships 1", Design: "Stalwart Defender", Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
		{
			Relations: []PlayerRelationship{friend, friend, enemy, friend},
			Designs:   Designs(DesignStalwartDefender),
			Fleets:    []ScenarioFleet{{Name: "Warships 2", Design: "Stalwart Defender", Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
		{
			Relations: []PlayerRelationship{enemy, enemy, friend, enemy},
			Designs:   Designs(DesignLongRangeScout),
			Fleets:    []ScenarioFleet{{Name: "Scout 3", Design: "Long Range Scout", Waypoints: []ScenarioWaypoint{{Warp: 5}}}},
		},
		// allied with the first two players, but far from the battle
		{Relations: []PlayerRelationship{friend, friend, enemy, friend}},
	}})

	u.Run((*turnGenerator).fleetBattle)

	absentAlly := u.Player(4)
	assert.Len(t, u.Player(1).BattleRecords, 1)
	assert.Len(t, absentAlly.BattleRecords, 1)
	allyMessages := 0
	for _, message := range absentAlly.Messages {
		if message.Type == PlayerMessageBattleAlly {
			allyMessages++
		}
	}
	assert.Equal(t, 1, allyMessages)
}

// test a fleet with repeat patrol orders
// it should intercept and kill one fleet, then
// return to base and target another
func Test_turn_fleetPatrolBattleRepeat(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationEnemy}}
	s.Players[1].Relations = []PlayerRelationship{{Relation: PlayerRelationEnemy}, {Relation: PlayerRelationFriend}}
	s.Players[0].Designs = Designs(DesignJihadCruiser, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})
	s.Planets[0].Starbase = "Starbase"
	s.Players[0].Fleets = []ScenarioFleet{
		{
			Design:       "Jihad Cruiser",
			At:           "Planet 1",
			RepeatOrders: true,
			Waypoints:    []ScenarioWaypoint{{To: "Planet 1", Warp: 5, Task: WaypointTaskPatrol}},
		},
	}
	s.Players[1].Designs = Designs(DesignLongRangeScout)
	s.Players[1].Fleets = []ScenarioFleet{
		{
			Name:      "Scout 2",
			Design:    "Long Range Scout",
			Position:  Vector{25, 0},
			Waypoints: []ScenarioWaypoint{{Position: Vector{25, 0}, Warp: 5}},
		},
		{
			Name:      "Scout 3",
			Design:    "Long Range Scout",
			Position:  Vector{-30, 0},
			Waypoints: []ScenarioWaypoint{{Position: Vector{-30, 0}, Warp: 5}},
		},
	}
	u := newTestUniverse(t, s)
	game, player1, player2 := u.Game, u.Player(1), u.Player(2)
	fleet1, fleet2, fleet3 := u.Fleet("Jihad Cruiser #1"), u.Fleet("Scout 2"), u.Fleet("Scout 3")
	planet := u.Planet("Planet 1")

	// generate a turn to setup the patrol target
	u.GenerateTurn()

	// fleet1 should target fleet2, then come back to patrol
	assert.Equal(t, 3, len(fleet1.Waypoints))
	assert.Equal(t, fleet2.PlayerNum, fleet1.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, fleet2.Num, fleet1.Waypoints[1].TargetNum)
	assert.Equal(t, planet.Num, fleet1.Waypoints[2].TargetNum)
	assert.Equal(t, WaypointTaskPatrol, fleet1.Waypoints[2].Task)

	// generate a turn to allow the player1 fleet to attack player2's fleet
	u.GenerateTurn()

	// fleet moves to intercept
	assert.Equal(t, fleet1.Position, fleet2.Position)

	// should have a battle record
	assert.Equal(t, 1, len(player1.BattleRecords))
	assert.Equal(t, 1, len(player2.BattleRecords))

	// scout was destroyed, salvage created
	assert.Equal(t, true, fleet2.Delete)
	assert.Equal(t, 1, len(game.Salvages))

	// fleet1 should be returning to base after killing fleet2
	assert.Equal(t, 2, len(fleet1.Waypoints))
	assert.Equal(t, planet.Num, fleet1.Waypoints[1].TargetNum)
	assert.Equal(t, MapObjectTypePlanet, fleet1.Waypoints[1].TargetType)

	// generate a turn to allow the fleet1 to return home
	// and target fleet 3
	u.GenerateTurn()

	// fleet1 should target fleet3
	assert.Equal(t, planet.Position, fleet1.Position)
	assert.Equal(t, planet.Num, fleet1.OrbitingPlanetNum)
	assert.Equal(t, 3, len(fleet1.Waypoints))
	assert.Equal(t, fleet3.PlayerNum, fleet1.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, fleet3.Num, fleet1.Waypoints[1].TargetNum)

}

// test a fleet with open ended patrol orders
// it should intercept and kill one fleet, then target
// another
func Test_turn_fleetPatrolKillPatrolAgain(t *testing.T) {
	s := TwoPlayerScenario()
	s.Players[0].Relations = []PlayerRelationship{{Relation: PlayerRelationFriend}, {Relation: PlayerRelationEnemy}}
	s.Players[1].Relations = []PlayerRelationship{{Relation: PlayerRelationEnemy}, {Relation: PlayerRelationFriend}}
	s.Players[0].Designs = Designs(DesignJihadCruiser, ShipDesign{Name: "Starbase", Hull: SpaceStation.Name})
	s.Planets[0].Starbase = "Starbase"
	s.Players[0].Fleets = []ScenarioFleet{
		{
			Design:       "Jihad Cruiser",
			At:           "Planet 1",
			RepeatOrders: false,
			Waypoints:    []ScenarioWaypoint{{To: "Planet 1", Warp: 5, Task: WaypointTaskPatrol}},
		},
	}
	s.Players[1].Designs = Designs(DesignLongRangeScout)
	s.Players[1].Fleets = []ScenarioFleet{
		{
			Name:      "Scout 2",
			Design:    "Long Range Scout",
			Position:  Vector{25, 0},
			Waypoints: []ScenarioWaypoint{{Position: Vector{25, 0}, Warp: 5}},
		},
		{
			Name:      "Scout 3",
			Design:    "Long Range Scout",
			Position:  Vector{-30, 0},
			Waypoints: []ScenarioWaypoint{{Position: Vector{-30, 0}, Warp: 5}},
		},
	}
	u := newTestUniverse(t, s)
	game, player1, player2 := u.Game, u.Player(1), u.Player(2)
	fleet1, fleet2, fleet3 := u.Fleet("Jihad Cruiser #1"), u.Fleet("Scout 2"), u.Fleet("Scout 3")

	// generate a turn to setup the patrol target
	u.GenerateTurn()

	// fleet1 should target fleet2
	assert.Equal(t, 2, len(fleet1.Waypoints))
	assert.Equal(t, fleet2.PlayerNum, fleet1.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, fleet2.Num, fleet1.Waypoints[1].TargetNum)

	// generate a turn to allow the player1 fleet to attack player2's fleet
	u.GenerateTurn()

	// fleet moves to intercept
	assert.Equal(t, fleet1.Position, fleet2.Position)

	// should have a battle record
	assert.Equal(t, 1, len(player1.BattleRecords))
	assert.Equal(t, 1, len(player2.BattleRecords))

	// scout was destroyed, salvage created
	assert.Equal(t, true, fleet2.Delete)
	assert.Equal(t, 1, len(game.Salvages))

	// fleet1 should now target fleet3
	assert.Equal(t, 2, len(fleet1.Waypoints))
	assert.Equal(t, fleet3.PlayerNum, fleet1.Waypoints[1].TargetPlayerNum)
	assert.Equal(t, fleet3.Num, fleet1.Waypoints[1].TargetNum)
}

func Test_turn_mysteryTraderSpawn(t *testing.T) {
	u := newTestUniverse(t, SingleUnitScenario())
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom()
	game.Year += game.Rules.MysteryTraderRules.MinYear

	// move to place
	u.Run((*turnGenerator).mysteryTraderSpawn)

	// should have consumed that waypoint and moved to the space
	assert.Equal(t, 1, len(game.MysteryTraders))
	mt := game.MysteryTraders[0]
	assert.Equal(t, 1, len(game.getMapObjectsAtPosition(mt.Position)))
}

func Test_turn_mysteryTraderMove(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom(1)
	mt := game.MysteryTraders[0]

	// move to place
	u.Run((*turnGenerator).mysteryTraderMove)

	// should have moved to our location
	assert.Equal(t, Vector{49, 0}, mt.Position)
	assert.Equal(t, 1, len(game.getMapObjectsAtPosition(mt.Position)))
}

func Test_turn_mysteryTraderMoveChangeCourse(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom(0)
	mt := game.MysteryTraders[0]

	// move to place
	u.Run((*turnGenerator).mysteryTraderMove)

	// should have changed course, so we won't move along the previous path
	assert.NotEqual(t, Vector{49, 0}, mt.Position)
	player := game.Players[0]
	assert.Equal(t, 1, len(player.Messages))
	assert.Equal(t, PlayerMessageMysteryTraderChangedCourse, player.Messages[0].Type)
}

func Test_turn_mysteryTraderFinished(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{49, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom(1, 1)
	mt := game.MysteryTraders[0]

	// move to place
	u.Run((*turnGenerator).mysteryTraderMove)

	// should have changed course, so we won't move along the previous path
	assert.Equal(t, Vector{49, 0}, mt.Position)
	assert.True(t, mt.Delete)
}

func Test_turn_mysteryTraderAgain(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{49, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom(1, 0)
	mt := game.MysteryTraders[0]

	// move to place
	u.Run((*turnGenerator).mysteryTraderMove)

	// should have changed course, so we won't move along the previous path
	assert.Equal(t, Vector{49, 0}, mt.Position)
	player := game.Players[0]
	assert.Equal(t, 1, len(player.Messages))
	assert.Equal(t, PlayerMessageMysteryTraderAgain, player.Messages[0].Type)
	assert.NotEqual(t, Vector{49, 0}, mt.Destination)
}

// A trader that speeds up and then leaves the same year doesn't announce the course change.
func Test_turn_mysteryTraderChangeCourseAndFinish(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{49, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	// changes course, only speeds up, doesn't make another pass
	game.Rules.random = newIntRandom(0, 1, 1)
	mt := game.MysteryTraders[0]

	u.Run((*turnGenerator).mysteryTraderMove)

	assert.Equal(t, 8, mt.WarpSpeed)
	assert.True(t, mt.Delete)
	assert.Empty(t, game.Players[0].Messages)
}

// A trader slows down a warp for another pass, and leaves if another trader is still around.
func Test_turn_mysteryTraderAgainRules(t *testing.T) {
	trader := func(position, destination Vector) MysteryTrader {
		return MysteryTrader{
			MapObject:     MapObject{Position: position},
			WarpSpeed:     10,
			Destination:   destination,
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		}
	}

	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{trader(Vector{}, Vector{100, 0})}
	u := newTestUniverse(t, s)
	u.Game.RandomEvents = true
	// no course change, another pass
	u.Game.Rules.random = newIntRandom(1, 0)
	u.Run((*turnGenerator).mysteryTraderMove)
	assert.False(t, u.Game.MysteryTraders[0].Delete)
	assert.Equal(t, 9, u.Game.MysteryTraders[0].WarpSpeed)

	// with a second trader far from its destination, the first one leaves instead
	s = SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{trader(Vector{}, Vector{100, 0}), trader(Vector{0, 500}, Vector{2000, 500})}
	u = newTestUniverse(t, s)
	u.Game.RandomEvents = true
	u.Game.Rules.random = newIntRandom(1, 0)
	u.Run((*turnGenerator).mysteryTraderMove)
	assert.True(t, u.Game.MysteryTraders[0].Delete)
	assert.False(t, u.Game.MysteryTraders[1].Delete)
}

func Test_turn_mysteryTraderMeetNoReward(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Player = NewPlayer(1, NewRace())
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = &testRandom{}
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be left alone
	assert.Equal(t, false, fleet.Delete)
	assert.Equal(t, PlayerMessageMysteryTraderMetWithoutReward, player.Messages[0].Type)
	assert.Equal(t, TechLevel{}, player.TechLevels)
}

func Test_turn_mysteryTraderMeetReward(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardResearch,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.Players[0].Player = NewPlayer(1, NewRace())
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = &testRandom{}
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be deleted, player gained tech
	assert.Equal(t, true, fleet.Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.Equal(t, TechLevel{Energy: 6}, player.TechLevels)
}

func Test_turn_mysteryTraderMeetRewardTech(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardTorpedo,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = &testRandom{}
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be deleted, player gained tech
	assert.Equal(t, true, fleet.Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.True(t, player.HasAcquiredTech(&AntiMatterTorpedo.Tech))
}

func Test_turn_mysteryTraderMeetRewardTechAlreadyAcquired(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardTorpedo,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.Players[0].Player = NewPlayer(1, NewRace())
	s.Players[0].Player.AcquiredTechs = map[string]bool{AntiMatterTorpedo.Name: true}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = &testRandom{}
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be deleted, player gained an additional tech
	assert.Equal(t, true, fleet.Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.Equal(t, 2, len(player.AcquiredTechs), "player should have acquired an additional tech. message is: %v", player.Messages[0])
}

func Test_turn_mysteryTraderMeetRewardShip(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardLifeboat,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.Players[0].Player = NewPlayer(1, NewRace())
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = newIntRandom()
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be deleted, player gained tech
	assert.Equal(t, true, fleet.Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.True(t, player.Messages[0].Spec.MysteryTrader.Ship.Name != "")
	assert.True(t, player.Messages[0].Spec.MysteryTrader.ShipCount != 0)

	// old fleet gone, new fleet should be a mystery trader design
	assert.Equal(t, 2, len(game.Fleets))
	assert.Equal(t, 2, len(player.Designs))
	rewardFleet := game.Fleets[1]
	design := player.Designs[1]
	assert.True(t, rewardFleet.Tokens[0].design.MysteryTrader)
	assert.True(t, rewardFleet.Tokens[0].Quantity > 0)
	assert.True(t, design.MysteryTrader)

}

func Test_turn_mysteryTraderMeetAlreadyRewarded(t *testing.T) {
	s := SingleUnitScenario()
	s.MysteryTraders = []MysteryTrader{
		{
			MapObject:     MapObject{Position: Vector{}},
			WarpSpeed:     7,
			Destination:   Vector{100, 0},
			RequestedBoon: 5000,
			RewardType:    MysteryTraderRewardTorpedo,
		},
	}
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.MysteryTraders[0].PlayersRewarded = map[int]bool{1: true}
	u := newTestUniverse(t, s)
	game := u.Game
	game.RandomEvents = true
	game.Rules.random = &testRandom{}
	fleet, player := u.Fleet("Long Range Scout #1"), u.Player(1)

	// meet mystery trader
	u.RunE((*turnGenerator).mysteryTraderMeet)

	// fleet should be deleted, player gained tech
	assert.Equal(t, PlayerMessageMysteryTraderAlreadyRewarded, player.Messages[0].Type)
	assert.False(t, fleet.Delete)
	assert.False(t, player.HasAcquiredTech(&AntiMatterTorpedo.Tech))
}

func Test_turn_buildMysteryTraderGenesisDevice(t *testing.T) {
	s := SingleUnitScenario()
	s.Planets[0].Cargo = Cargo{1000, 1000, 1000, 10000}
	s.Planets[0].Defenses, s.Planets[0].Mines, s.Planets[0].Factories = 100, 1000, 1000
	s.Planets[0].ProductionQueue = []ScenarioProductionQueueItem{{Type: QueueItemTypeGenesisDevice, Quantity: 1}}
	u := newTestUniverse(t, s)
	u.Game.Rules.MysteryTraderRules.GenesisDeviceCost = Cost{0, 0, 0, 100}

	// generate a turn to build a starbase
	u.GenerateTurn()

	// should have an upgraded starbase at the planet, and the other should be
	// marked for deletion
	// TODO: not sure how to test this. Random number gen I guess...
}

func Test_turn_productionQueueMessages(t *testing.T) {
	for _, tt := range []struct {
		name      string
		queue     []ScenarioProductionQueueItem
		resources int
		want      PlayerMessageType
	}{
		{name: "empty", resources: 100, want: PlayerMessagePlanetProductionQueueEmpty},
		{name: "completed", queue: []ScenarioProductionQueueItem{{Type: QueueItemTypeMine, Quantity: 1}}, resources: 100, want: PlayerMessagePlanetProductionQueueComplete},
		{name: "blocked", queue: []ScenarioProductionQueueItem{{Type: QueueItemTypeMine, Quantity: 1}}, resources: 0},
		{name: "automatic", queue: []ScenarioProductionQueueItem{{Type: QueueItemTypeAutoMines, Quantity: 1}}, resources: 100},
		{name: "canceled", queue: []ScenarioProductionQueueItem{{Type: QueueItemTypeShipToken, Design: "Long Range Scout", Quantity: 1}}, resources: 100, want: PlayerMessagePlanetProductionQueueEmpty},
		{name: "completed and canceled", queue: []ScenarioProductionQueueItem{{Type: QueueItemTypeMine, Quantity: 1}, {Type: QueueItemTypeShipToken, Design: "Long Range Scout", Quantity: 1}}, resources: 100, want: PlayerMessagePlanetProductionQueueEmpty},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := SingleUnitScenario()
			s.Planets[0].ProductionQueue = tt.queue
			u := newTestUniverse(t, s)
			planet := u.Game.Planets[0]
			planet.Spec.ResourcesPerYearAvailable = tt.resources
			planet.Cargo.Ironium, planet.Cargo.Boranium, planet.Cargo.Germanium = 1000, 1000, 1000
			u.RunE((*turnGenerator).planetProduction)
			empty := u.Messages(1, PlayerMessagePlanetProductionQueueEmpty)
			complete := u.Messages(1, PlayerMessagePlanetProductionQueueComplete)
			if tt.want == PlayerMessageNone {
				assert.Empty(t, empty)
				assert.Empty(t, complete)
			} else {
				messages := append(empty, complete...)
				require.Len(t, messages, 1)
				assert.Equal(t, tt.want, messages[0].Type)
				assert.Equal(t, planet.Num, messages[0].TargetNum)
			}
		})
	}
}

func Test_turn_fleetUnloadColonistsOnPlanetThatDiedThisTurn(t *testing.T) {
	newUniverse := func(owner int) *testUniverse {
		s := TwoPlayerScenario()
		s.Players[1].Player = AIPlayer("Player 2").Player
		s.Players[0].Fleets[0].At = "Planet 2"
		s.Players[0].Fleets[0].Cargo = Cargo{Colonists: 10}
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{
			To:             "Planet 2",
			Task:           WaypointTaskTransport,
			TransportTasks: WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionUnloadAll}},
		}}
		s.Planets[1].Owner = owner
		return newTestUniverse(t, s)
	}

	t.Run("take over a planet whose population died this turn", func(t *testing.T) {
		u := newUniverse(2)
		planet, fleet := u.Planet("Planet 2"), u.FleetFor(1, "Long Range Scout #1")
		u.turn.planetInit()
		// bombed out before we unload
		planet.emptyPlanet()

		u.turn.fleetUnload()
		u.turn.resolveColonistDrops()

		assert.Equal(t, 1, planet.PlayerNum)
		assert.Equal(t, 1000, planet.GetPopulation())
		assert.Equal(t, 0, fleet.Cargo.Colonists)
		assert.Len(t, u.Messages(2, PlayerMessagePlanetInvaded), 1)
	})

	t.Run("retake our own planet that died this turn", func(t *testing.T) {
		u := newUniverse(1)
		planet := u.Planet("Planet 2")
		u.turn.planetInit()
		planet.emptyPlanet()

		u.turn.fleetUnload()
		u.turn.resolveColonistDrops()

		assert.Equal(t, 1, planet.PlayerNum)
		assert.Equal(t, 1000, planet.GetPopulation())
	})

	t.Run("planets empty at the start of the turn can't be taken", func(t *testing.T) {
		u := newUniverse(2)
		planet, fleet := u.Planet("Planet 2"), u.FleetFor(1, "Long Range Scout #1")
		planet.emptyPlanet()
		u.turn.planetInit()

		u.turn.fleetUnload()

		assert.False(t, planet.Owned())
		assert.Equal(t, 10, fleet.Cargo.Colonists)
		assert.Len(t, u.Messages(1, PlayerMessageFleetTransportInvalid), 1)
	})
}

func Test_turn_calculatePlayerScore(t *testing.T) {
	const noStarbase = -2
	planet := func(owner, population, resources, dock int) *Planet {
		return &Planet{MapObject: MapObject{PlayerNum: owner}, Cargo: Cargo{Colonists: population / 100},
			Spec: PlanetSpec{ResourcesPerYear: resources, PlanetStarbaseSpec: PlanetStarbaseSpec{HasStarbase: dock != noStarbase, DockCapacity: dock}}}
	}
	fleet := func(owner, power, quantity int, deleted bool) *Fleet {
		return &Fleet{MapObject: MapObject{PlayerNum: owner, Delete: deleted},
			Tokens: []ShipToken{{Quantity: quantity, design: &ShipDesign{Spec: ShipDesignSpec{PowerRating: power}}}}}
	}
	planets := func(count int) []*Planet {
		result := make([]*Planet, count)
		for i := range result {
			result[i] = planet(1, 0, 0, noStarbase)
		}
		return result
	}
	tests := []struct {
		name    string
		planets []*Planet
		fleets  []*Fleet
		tech    TechLevel
		want    PlayerScore
	}{
		{name: "empty", want: PlayerScore{}},
		{name: "no phantom ship points", planets: planets(10), want: PlayerScore{Planets: 10}},
		{name: "population below 100k", planets: []*Planet{planet(1, 100, 0, noStarbase)}, want: PlayerScore{Planets: 1, Score: 1}},
		{name: "population at 100k", planets: []*Planet{planet(1, 100000, 0, noStarbase)}, want: PlayerScore{Planets: 1, Score: 1}},
		{name: "population above 100k", planets: []*Planet{planet(1, 100100, 0, noStarbase)}, want: PlayerScore{Planets: 1, Score: 2}},
		{name: "population at cap", planets: []*Planet{planet(1, 600000, 0, noStarbase)}, want: PlayerScore{Planets: 1, Score: 6}},
		{name: "population over cap", planets: []*Planet{planet(1, 900000, 0, noStarbase)}, want: PlayerScore{Planets: 1, Score: 6}},
		{name: "resource remainder", planets: []*Planet{planet(1, 0, 59, noStarbase)}, want: PlayerScore{Planets: 1, Resources: 59, Score: 1}},
		{name: "resources summed before division", planets: []*Planet{planet(1, 0, 15, noStarbase), planet(1, 0, 15, noStarbase)}, want: PlayerScore{Planets: 2, Resources: 30, Score: 1}},
		{name: "negative resources", planets: []*Planet{planet(1, 0, -30, noStarbase)}, want: PlayerScore{Planets: 1}},
		{name: "orbital fort", planets: []*Planet{planet(1, 0, 0, 0)}, want: PlayerScore{Planets: 1}},
		{name: "space dock", planets: []*Planet{planet(1, 0, 0, 200)}, want: PlayerScore{Planets: 1, Starbases: 1, Score: 3}},
		{name: "unlimited dock", planets: []*Planet{planet(1, 0, 0, UnlimitedSpaceDock)}, want: PlayerScore{Planets: 1, Starbases: 1, Score: 3}},
		{name: "odd unarmed count", planets: planets(10), fleets: []*Fleet{fleet(1, 0, 3, false)}, want: PlayerScore{Planets: 10, UnarmedShips: 3, Score: 1}},
		{name: "unarmed planet cap", planets: planets(10), fleets: []*Fleet{fleet(1, 0, 20, false)}, want: PlayerScore{Planets: 10, UnarmedShips: 20, Score: 5}},
		{name: "escorts below cap", planets: planets(10), fleets: []*Fleet{fleet(1, 1, 6, false)}, want: PlayerScore{Planets: 10, EscortShips: 6, Score: 12}},
		{name: "escorts over cap", planets: planets(10), fleets: []*Fleet{fleet(1, 1999, 20, false)}, want: PlayerScore{Planets: 10, EscortShips: 20, Score: 20}},
		{name: "capital threshold", planets: planets(10), fleets: []*Fleet{fleet(1, 2000, 1, false)}, want: PlayerScore{Planets: 10, CapitalShips: 1, Score: 7}},
		{name: "capital formula", planets: planets(30), fleets: []*Fleet{fleet(1, 3000, 20, false)}, want: PlayerScore{Planets: 30, CapitalShips: 20, Score: 96}},
		{name: "ships without planets", fleets: []*Fleet{fleet(1, 2000, 20, false)}, want: PlayerScore{CapitalShips: 20}},
		{name: "foreign assets ignored", planets: []*Planet{planet(2, 600000, 300, 200)}, fleets: []*Fleet{fleet(2, 2000, 20, false)}, want: PlayerScore{}},
		{name: "deleted fleets ignored", fleets: []*Fleet{fleet(1, 2000, 20, true)}, want: PlayerScore{}},
		{name: "eliminated technology ignored", tech: TechLevel{Energy: 26}, want: PlayerScore{}},
		{name: "technology level 3", planets: planets(1), tech: TechLevel{Energy: 3}, want: PlayerScore{Planets: 1, TechLevels: 3, Score: 3}},
		{name: "technology level 4", planets: planets(1), tech: TechLevel{Energy: 4}, want: PlayerScore{Planets: 1, TechLevels: 4, Score: 5}},
		{name: "technology level 6", planets: planets(1), tech: TechLevel{Energy: 6}, want: PlayerScore{Planets: 1, TechLevels: 6, Score: 9}},
		{name: "technology level 7", planets: planets(1), tech: TechLevel{Energy: 7}, want: PlayerScore{Planets: 1, TechLevels: 7, Score: 12}},
		{name: "technology level 9", planets: planets(1), tech: TechLevel{Energy: 9}, want: PlayerScore{Planets: 1, TechLevels: 9, Score: 18}},
		{name: "technology level 10", planets: planets(1), tech: TechLevel{Energy: 10}, want: PlayerScore{Planets: 1, TechLevels: 10, Score: 22}},
		{name: "all technology fields", planets: planets(1), tech: TechLevel{Energy: 1, Weapons: 2, Propulsion: 3, Construction: 4, Electronics: 7, Biotechnology: 10}, want: PlayerScore{Planets: 1, TechLevels: 27, Score: 45}},
		{name: "combined score", planets: []*Planet{planet(1, 100100, 30, 200), planet(1, 700000, 59, 0)}, fleets: []*Fleet{fleet(1, 0, 4, false), fleet(1, 1999, 3, false), fleet(1, 2000, 2, false)}, tech: TechLevel{Energy: 4}, want: PlayerScore{Planets: 2, Starbases: 1, UnarmedShips: 4, EscortShips: 3, CapitalShips: 2, TechLevels: 4, Resources: 89, Score: 31}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			game := &FullGame{Universe: &Universe{Planets: tt.planets, Fleets: tt.fleets}}
			turn := turnGenerator{game: game}
			player := &Player{Num: 1, TechLevels: tt.tech}
			assert.Equal(t, tt.want, turn.calculatePlayerScore(player))
		})
	}
}

func Test_turn_calculatePlayerScorePopulationSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		owner, colonists     int
		wantPopulationPoints int
	}{
		{name: "loading", owner: 1, colonists: 1, wantPopulationPoints: 3},
		{name: "unloading", owner: 1, colonists: 6000, wantPopulationPoints: 3},
		{name: "changed owner", owner: 2, colonists: 1, wantPopulationPoints: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{{}, {}}, Planets: []ScenarioPlanet{{Name: "Colony", Owner: 1, Cargo: Cargo{Colonists: 2500}}}})
			planet := u.Planet("Colony")
			before := u.turn.calculatePlayerScore(u.Player(1))
			u.Run((*turnGenerator).captureScorePopulations)
			planet.PlayerNum, planet.Cargo.Colonists = tt.owner, tt.colonists
			u.Recompute()
			player := u.Player(tt.owner)
			score := u.turn.calculatePlayerScore(player)
			if tt.owner == 1 {
				assert.Equal(t, before, score)
			} else {
				assert.Equal(t, planet.Spec.ResourcesPerYear, score.Resources)
				assert.Equal(t, tt.wantPopulationPoints+score.Resources/30+18, score.Score)
			}
			assert.Equal(t, tt.colonists, planet.Cargo.Colonists)
		})
	}
}

func Test_turn_calculateScores(t *testing.T) {
	tests := []struct {
		name                string
		resources, previous []int
		conditions          VictoryConditions
		year                int
		wantRanks           []int
		wantVictors         []bool
	}{
		{name: "current turn comparisons", resources: []int{5970, 8970}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsSecondPlaceScore), ExceedsSecondPlaceScore: 100, NumCriteriaRequired: 1, YearsPassed: 50}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "before victory evaluation starts", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200, NumCriteriaRequired: 1}, year: 2419, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "victory evaluation starts", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200, NumCriteriaRequired: 1}, year: 2420, wantRanks: []int{2, 1}, wantVictors: []bool{true, true}},
		{name: "highest scorer", resources: []int{6000, 9000, 1500}, previous: []int{500, 50, 10}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionHighestScoreAfterYears), HighestScoreAfterYears: 80, NumCriteriaRequired: 1, YearsPassed: 50}, year: 2481, wantRanks: []int{2, 1, 3}, wantVictors: []bool{false, true, false}},
		{name: "tied highest", resources: []int{3000, 3000, 1500}, previous: []int{10, 10, 10}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionHighestScoreAfterYears), HighestScoreAfterYears: 80, NumCriteriaRequired: 1}, year: 2481, wantRanks: []int{1, 1, 3}, wantVictors: []bool{false, false, false}},
		{name: "simultaneous winners", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200, NumCriteriaRequired: 1}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{true, true}},
		{name: "minimum year", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200, NumCriteriaRequired: 1, YearsPassed: 50}, year: 2449, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "disabled conditions do not count", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 1000, NumCriteriaRequired: 1}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "no enabled criteria", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{NumCriteriaRequired: 1}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "zero required", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{false, false}},
		{name: "clamp required criteria", resources: []int{6000, 9000}, previous: []int{50, 50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionExceedsScore), ExceedsScore: 200, NumCriteriaRequired: 2}, year: 2481, wantRanks: []int{2, 1}, wantVictors: []bool{true, true}},
		{name: "single player", resources: []int{9000}, previous: []int{50}, conditions: VictoryConditions{Conditions: Bitmask(VictoryConditionHighestScoreAfterYears), HighestScoreAfterYears: 80, NumCriteriaRequired: 1}, year: 2481, wantRanks: []int{1}, wantVictors: []bool{false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := TestScenario{}
			for range tt.resources {
				s.Players = append(s.Players, ScenarioPlayer{})
			}
			u := newTestUniverse(t, s)
			u.Game.Year, u.Game.VictoryConditions = tt.year, tt.conditions
			for i, resources := range tt.resources {
				player := u.Player(i + 1)
				player.TechLevels = TechLevel{}
				player.ScoreHistory = []PlayerScore{{Score: tt.previous[i]}}
				u.Game.Planets = append(u.Game.Planets, &Planet{MapObject: MapObject{PlayerNum: i + 1}, Spec: PlanetSpec{ResourcesPerYear: resources}})
			}
			u.Run((*turnGenerator).calculateScores)
			anyVictor := false
			wantMessages := 0
			for _, victor := range tt.wantVictors {
				if victor {
					wantMessages++
				}
			}
			for i, player := range u.Game.Players {
				assert.Len(t, player.ScoreHistory, 2)
				assert.Equal(t, PlayerScore{Score: tt.previous[i]}, player.ScoreHistory[0])
				assert.Equal(t, tt.wantRanks[i], player.GetScore().Rank)
				assert.Equal(t, tt.wantVictors[i], player.Victor)
				if u.Game.YearsPassed() < u.Game.Rules.ShowPublicScoresAfterYears {
					assert.Zero(t, player.AchievedVictoryConditions)
					assert.Zero(t, player.GetScore().AchievedVictoryConditions)
				}
				anyVictor = anyVictor || player.Victor
				victoryMessages := 0
				for _, message := range player.Messages {
					if message.Type == PlayerMessagePlayerVictor {
						victoryMessages++
					}
				}
				assert.Equal(t, wantMessages, victoryMessages)
			}
			assert.Equal(t, anyVictor, u.Game.VictorDeclared)
			if anyVictor {
				for _, player := range u.Game.Players {
					player.Messages = nil
				}
				u.Run((*turnGenerator).checkVictory)
				for _, player := range u.Game.Players {
					assert.Empty(t, player.Messages)
				}
			}
		})
	}
}

func Test_turn_checkVictoryLastSurvivor(t *testing.T) {
	u := newTestUniverse(t, TestScenario{Players: []ScenarioPlayer{{}, {}}, Planets: []ScenarioPlanet{{Name: "Colony", Owner: 2, Cargo: Cargo{Colonists: 1000}}}})
	u.Game.Year = 2401
	u.Run((*turnGenerator).calculateScores)
	assert.False(t, u.Player(1).Victor)
	assert.False(t, u.Player(2).Victor)
	assert.False(t, u.Game.VictorDeclared)
	for _, player := range u.Game.Players {
		assert.Zero(t, player.AchievedVictoryConditions)
		assert.Zero(t, player.GetScore().AchievedVictoryConditions)
		assert.Empty(t, player.Messages)
	}

	u.Game.Year = u.Game.Rules.StartingYear + u.Game.Rules.ShowPublicScoresAfterYears
	u.Run((*turnGenerator).calculateScores)
	assert.False(t, u.Player(1).Victor)
	assert.True(t, u.Player(2).Victor)
	assert.True(t, u.Game.VictorDeclared)
}

func Test_turn_scoreAfterWaypointOneLoading(t *testing.T) {
	generate := func(load bool) *testUniverse {
		s := singleFleetScenario(DesignTeamster)
		s.Players[0].Fleets[0].Quantity = 2
		s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Planet 1", Warp: 5}, {To: "Planet 1", Warp: 5}}
		if load {
			wp := &s.Players[0].Fleets[0].Waypoints[1]
			wp.Task = WaypointTaskTransport
			wp.TransportTasks = WaypointTransportTasks{Colonists: WaypointTransportTask{Action: TransportActionLoadAll}}
		}
		u := newTestUniverse(t, s)
		u.GenerateTurn()
		return u
	}
	plain, loaded := generate(false), generate(true)
	assert.Greater(t, loaded.Fleet("Teamster #1").Cargo.Colonists, 0)
	assert.Less(t, loaded.Planet("Planet 1").Cargo.Colonists, plain.Planet("Planet 1").Cargo.Colonists)
	assert.Equal(t, plain.Player(1).GetScore(), loaded.Player(1).GetScore())
	loaded.Player(1).ResearchAmount = 0
	loaded.GenerateTurn()
	assert.Less(t, loaded.Player(1).GetScore().Resources, plain.Player(1).GetScore().Resources)
}

func Test_turn_playerResearchGRAndSS(t *testing.T) {
	t.Run("GR spends half on the primary field and 15% on the others, rounded up", func(t *testing.T) {
		s := SingleUnitScenario()
		s.Players[0].Player = NewPlayer(1, NewRace().WithLRT(GR)).WithTechLevels(TechLevel{20, 20, 20, 20, 20, 20})
		u := newTestUniverse(t, s)
		p := u.Player(1)
		p.Researching = Energy

		require.NoError(t, u.turn.playerResearch(map[int]int{1: 1001}))
		assert.Equal(t, TechLevel{501, 151, 151, 151, 151, 151}, p.TechLevelsSpent)
	})
	t.Run("SS steals the average of living players", func(t *testing.T) {
		s := TestScenario{Players: []ScenarioPlayer{
			{Player: NewPlayer(1, NewRace()).WithTechLevels(TechLevel{20, 20, 20, 20, 20, 20})},
			{Player: NewPlayer(2, NewRace().WithPRT(SS)).WithTechLevels(TechLevel{20, 20, 20, 20, 20, 20})},
			{}, // dead player, no planets or fleets
		}, Planets: []ScenarioPlanet{{Name: "Donor", Owner: 1, Cargo: Cargo{Colonists: 1000}}, {Name: "Thief", Owner: 2, Cargo: Cargo{Colonists: 1000}}}}
		u := newTestUniverse(t, s)
		u.Player(1).Researching = Energy

		require.NoError(t, u.turn.playerResearch(map[int]int{1: 1000}))
		assert.Equal(t, 250, u.Player(2).TechLevelsSpent.Energy)
	})
}

func Test_turn_discoverArtifact(t *testing.T) {
	tests := []struct {
		name                   string
		population, roll, want int
		randomEvents           bool
	}{
		{"maximum bonus", 1000, 300, 400, true},
		{"small colonies get a smaller bonus", 500, 300, 200, true},
		{"random events disabled", 1000, 300, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTestUniverse(t, SingleUnitScenario())
			p, planet := u.Player(1), u.Planet("Planet 1")
			p.TechLevels = TechLevel{20, 20, 20, 20, 20, 20}
			p.Researching = Energy
			planet.setPopulation(tt.population)
			planet.RandomArtifact = true
			u.Game.RandomEvents = tt.randomEvents
			u.Game.Rules.random = newIntRandom(0, tt.roll)

			u.turn.discoverArtifact(planet)

			assert.False(t, planet.RandomArtifact)
			assert.Equal(t, tt.want, p.TechLevelsSpent.Energy)
		})
	}
}

func Test_turn_fleetColonizeDiscoversArtifact(t *testing.T) {
	s := TestScenario{Players: []ScenarioPlayer{{Player: NewPlayer(1, NewRace()).WithTechLevels(TechLevel{20, 20, 20, 20, 20, 20}), Designs: Designs(DesignSantaMaria), Fleets: []ScenarioFleet{{Design: "Santa Maria", At: "Target", Cargo: Cargo{Colonists: 1}, Waypoints: []ScenarioWaypoint{{To: "Target", Task: WaypointTaskColonize}}}}}}, Planets: []ScenarioPlanet{{Name: "Target"}}}
	u := newTestUniverse(t, s)
	u.Planet("Target").RandomArtifact = true
	u.Game.RandomEvents = true
	u.Game.Rules.random = newIntRandom(0, 300)

	u.turn.fleetColonize()
	u.turn.resolveColonistDrops()

	// 100 colonists find 10% of a 400 resource artifact
	assert.Equal(t, 1, u.Planet("Target").PlayerNum)
	assert.Equal(t, 40, u.Player(1).TechLevelsSpent.Energy)
	assert.False(t, u.Planet("Target").RandomArtifact)
}

func Test_turn_permaformSmallColony(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace().WithPRT(CA).withImmuneGrav(true))
	s.Planets[0].Hab = ScenarioValue(Hab{40, 40, 40})
	s.Planets[0].BaseHab = s.Planets[0].Hab
	s.Planets[0].Cargo = Cargo{Colonists: 500}
	u := newTestUniverse(t, s)
	planet := u.Planet("Planet 1")

	// a small colony has a proportionally smaller chance
	u.Game.Rules.random = newFloat64Random(.049).addInts(1)
	u.Run((*turnGenerator).permaform)
	assert.Equal(t, Hab{40, 41, 40}, planet.BaseHab)

	// immune axes are never permaformed
	u.Game.Rules.random = newFloat64Random(0).addInts(0)
	u.Run((*turnGenerator).permaform)
	assert.Equal(t, 40, planet.BaseHab.Grav)
}

func Test_turn_fleetRemoteTerraformEnemyStarbase(t *testing.T) {
	s := TestScenario{Players: []ScenarioPlayer{
		{Designs: Designs(DesignRemoteTerraformer), Fleets: []ScenarioFleet{{Design: "Remote Terraformer", At: "Target"}}},
		{Designs: Designs(ShipDesign{Name: "Base", Hull: SpaceStation.Name})},
	}, Planets: []ScenarioPlanet{{Name: "Target", Owner: 2, Cargo: Cargo{Colonists: 1000}, Starbase: "Base", Hab: ScenarioValue(Hab{50, 50, 50})}}}
	u := newTestUniverse(t, s)
	u.Player(1).Relations[1].Relation = PlayerRelationEnemy
	planet := u.Planet("Target")
	before := planet.Hab

	// the starbase protects the planet
	u.Run((*turnGenerator).fleetRemoteTerraform)
	assert.Equal(t, before, planet.Hab)

	planet.Spec.HasStarbase = false
	planet.Starbase = nil
	u.Run((*turnGenerator).fleetRemoteTerraform)
	assert.NotEqual(t, before, planet.Hab)
}

func Test_turn_randomPlanetaryChange(t *testing.T) {
	u := newTestUniverse(t, SingleUnitScenario())
	u.Game.RandomEvents = true
	u.Game.Year = 2420
	planet := u.Planet("Planet 1")
	planet.Hab, planet.BaseHab = Hab{98, 50, 50}, Hab{95, 50, 50}
	planet.ProductionQueue = []ProductionQueueItem{{Type: QueueItemTypeMine, Quantity: 1}, {Type: QueueItemTypeAutoMines, Quantity: 10}}
	u.Game.Rules.random = newFloat64Random(0).addInts(0, 0, 0, 2, 0) // gravity +8

	u.Run((*turnGenerator).randomPlanetaryChange)

	// both habs clamp, and manual production is cancelled
	assert.Equal(t, 99, planet.Hab.Grav)
	assert.Equal(t, 99, planet.BaseHab.Grav)
	assert.Equal(t, planet.Hab.Subtract(planet.BaseHab), planet.TerraformedAmount)
	assert.Equal(t, []ProductionQueueItem{{Type: QueueItemTypeAutoMines, Quantity: 10}}, planet.ProductionQueue)
	messages := u.Messages(1, PlayerMessagePlanetClimateChange)
	if assert.Len(t, messages, 1) {
		assert.Equal(t, 1, messages[0].Spec.Amount)
		assert.Equal(t, 99, messages[0].Spec.Amount2)
	}
}

func Test_turn_scrapFleetTechTrade(t *testing.T) {
	s := TestScenario{Players: []ScenarioPlayer{
		{Player: NewPlayer(1, NewRace()).WithTechLevels(TechLevel{20, 20, 20, 20, 20, 20}), Designs: Designs(DesignLongRangeScout), Fleets: []ScenarioFleet{{Design: "Long Range Scout", At: "Target"}}},
		{Designs: Designs(ShipDesign{Name: "Base", Hull: SpaceStation.Name})},
	}, Planets: []ScenarioPlanet{{Name: "Target", Owner: 2, Cargo: Cargo{Colonists: 1000}, Starbase: "Base"}}}
	u := newTestUniverse(t, s)
	u.Game.Rules.random = &testRandom{}
	receiver := u.Player(2)
	fleet := u.Game.Fleets[0]
	fleet.Tokens[0].design.Spec.TechLevel = TechLevel{Energy: 10}
	receiver.TechLevels = TechLevel{Energy: 2}
	receiver.Researching = Energy
	receiver.TechLevelsSpent.Energy = 37

	u.turn.scrapFleet(fleet, false)

	// the starbase owner gains the level, keeps research already spent, and learns the new shield once
	assert.Equal(t, 3, receiver.TechLevels.Energy)
	assert.Equal(t, 37, receiver.TechLevelsSpent.Energy)
	assert.True(t, receiver.techLevelGained)
	assert.Equal(t, 1, len(slices.DeleteFunc(slices.Clone(receiver.TechsJustGained), func(tech *Tech) bool { return tech.Name != CowHideShield.Name })))
}

func Test_turn_mysteryTraderMeetRequiresTarget(t *testing.T) {
	toTrader := []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s := TestScenario{
		Players: []ScenarioPlayer{
			{Designs: Designs(DesignLongRangeScout), Fleets: []ScenarioFleet{
				{Name: "Trader Bound", Design: "Long Range Scout", Cargo: Cargo{Ironium: 5000}, Waypoints: toTrader},
				{Name: "Bystander", Design: "Long Range Scout", Cargo: Cargo{Ironium: 5000}},
			}},
			{Designs: Designs(DesignLongRangeScout), Fleets: []ScenarioFleet{
				{Name: "Trader Bound", Design: "Long Range Scout", Cargo: Cargo{Ironium: 5000}, Waypoints: toTrader},
			}},
		},
		MysteryTraders: []MysteryTrader{*newMysteryTrader(Vector{}, 1, 7, Vector{100, 0}, 5000, MysteryTraderRewardResearch)},
	}
	u := newTestUniverse(t, s)
	u.Game.RandomEvents = true
	u.Game.Rules.random = &testRandom{}

	u.RunE((*turnGenerator).mysteryTraderMeet)

	// each player targeting the trader meets it, the bystander is left alone
	assert.True(t, u.FleetFor(1, "Trader Bound").Delete)
	assert.True(t, u.FleetFor(2, "Trader Bound").Delete)
	assert.False(t, u.FleetFor(1, "Bystander").Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.Len(t, u.Messages(2, PlayerMessageMysteryTraderMetWithReward), 1)
	assert.Empty(t, u.Messages(1, PlayerMessageMysteryTraderAlreadyRewarded))
}

func Test_turn_mysteryTraderMeetAfterChase(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Fleets[0].At = ""
	s.Players[0].Fleets[0].Position = Vector{X: -20}
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{Position: Vector{X: -20}}, {To: "Mystery Trader #1", Warp: 9}}
	s.MysteryTraders = []MysteryTrader{*newMysteryTrader(Vector{}, 1, 7, Vector{100, 0}, 5000, MysteryTraderRewardResearch)}
	u := newTestUniverse(t, s)
	u.Game.RandomEvents = true
	u.Game.Rules.random = &testRandom{}
	fleet := u.Fleet("Long Range Scout #1")

	// the trader moves away before the fleet moves, the fleet follows and still meets it
	mt := u.Game.MysteryTraders[0]
	start := mt.Position
	mt.Position = Vector{49, 0}
	u.Game.moveMysteryTrader(mt, start)
	u.Run((*turnGenerator).fleetMove)
	assert.Equal(t, mt.Position, fleet.Position)

	u.RunE((*turnGenerator).mysteryTraderMeet)
	assert.True(t, fleet.Delete)
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithReward), 1)
}

func Test_turn_mysteryTraderMeetMaxTechNoReward(t *testing.T) {
	s := SingleUnitScenario()
	s.Players[0].Player = NewPlayer(1, NewRace()).WithTechLevels(TechLevel{26, 26, 26, 26, 26, 26})
	s.Players[0].Fleets[0].Cargo = Cargo{Ironium: 5000}
	s.Players[0].Fleets[0].Waypoints = []ScenarioWaypoint{{To: "Mystery Trader #1", Warp: 5}}
	s.MysteryTraders = []MysteryTrader{*newMysteryTrader(Vector{}, 1, 7, Vector{100, 0}, 5000, MysteryTraderRewardResearch)}
	u := newTestUniverse(t, s)
	u.Game.RandomEvents = true
	u.Game.Rules.random = newIntRandom(0) // the 1 in 5 roll for no part

	u.RunE((*turnGenerator).mysteryTraderMeet)

	// the trader still takes the minerals
	assert.True(t, u.Fleet("Long Range Scout #1").Delete)
	assert.True(t, u.Game.MysteryTraders[0].rewardedPlayer(1))
	assert.Len(t, u.Messages(1, PlayerMessageMysteryTraderMetWithoutReward), 1)
}

func Test_turn_productionQueueNotes(t *testing.T) {
	s := TestScenario{Players: []ScenarioPlayer{{
		Player:  NewPlayer(1, NewRace()),
		Designs: Designs(ShipDesign{Name: "Starbase", Hull: SpaceStation.Name}, DesignSmallFreighter),
	}}, Planets: []ScenarioPlanet{{
		Name: "Home", Owner: 1, Cargo: Cargo{Colonists: 1000}, Starbase: "Starbase",
		ProductionQueue: []ScenarioProductionQueueItem{
			{Type: QueueItemTypeMine, Quantity: 2, Note: "for the germ shortage"},
			{Type: QueueItemTypeAutoFactories, Quantity: 1, Note: "auto items don't remind"},
			{Type: QueueItemTypeShipToken, Design: "Small Freighter", Quantity: 2, Note: "colonizing Xyz"},
			{Type: QueueItemTypeFactory, Quantity: 1},
		},
	}}}
	u := newTestUniverse(t, s)
	player, planet := u.Player(1), u.Game.Planets[0]
	planet.Spec.ResourcesPerYearAvailable = 10000
	planet.Cargo.Ironium, planet.Cargo.Boranium, planet.Cargo.Germanium = 10000, 10000, 10000
	u.RunE((*turnGenerator).planetProduction)

	// the mines remind the player with their own message, the factories had no note
	notes := u.Messages(1, PlayerMessagePlanetBuiltNote)
	require.Len(t, notes, 1)
	assert.Equal(t, QueueItemTypeMine, notes[0].Spec.QueueItemType)
	assert.Equal(t, 2, notes[0].Spec.Amount)
	assert.Equal(t, "for the germ shortage", notes[0].Spec.Note)
	assert.Equal(t, planet.Num, notes[0].TargetNum)

	// the ships carry the note in the built message, and it stays with the new fleet
	built := u.Messages(1, PlayerMessageFleetBuilt)
	require.Len(t, built, 1)
	assert.Equal(t, "colonizing Xyz", built[0].Spec.Note)
	require.Len(t, player.NewNotes, 1)
	note := player.NewNotes[0]
	assert.Equal(t, "colonizing Xyz", note.Text)
	assert.Equal(t, MapObjectTypeFleet, note.TargetType)
	assert.Equal(t, built[0].TargetNum, note.TargetNum)
	assert.Equal(t, 1, note.TargetPlayerNum)
	assert.NoError(t, note.Validate(u.Game.Area))
}

func Test_cleanProductionQueueNotes(t *testing.T) {
	queue := []ProductionQueueItem{{Type: QueueItemTypeMine, Quantity: 1, Note: "  more mines \n"}}
	require.NoError(t, cleanProductionQueueNotes(queue))
	assert.Equal(t, "more mines", queue[0].Note)

	queue[0].Note = strings.Repeat("é", QueueItemNoteMaxLength)
	assert.NoError(t, cleanProductionQueueNotes(queue))
	queue[0].Note += "!"
	assert.Error(t, cleanProductionQueueNotes(queue))
}

func Test_turn_dropSalvage(t *testing.T) {
	u := newTestUniverse(t, SingleUnitScenario())
	planet := u.Planet("Planet 1")
	u.Game.buildMaps(u.Game.Players)

	// salvage isn't left over a planet, even for ships without minerals
	assert.Nil(t, u.turn.dropSalvage(planet.Position, 1, Cargo{}))
	assert.Nil(t, u.turn.dropSalvage(planet.Position, 1, Cargo{Ironium: 10}))
	assert.Empty(t, u.Game.Salvages)

	// colonists don't count, so ships with only colonists still leave a little salvage
	salvage := u.turn.dropSalvage(Vector{10, 0}, 1, Cargo{Colonists: 10})
	require.NotNil(t, salvage)
	assert.Greater(t, salvage.Cargo.Total(), 0)
	assert.Zero(t, salvage.Cargo.Colonists)
}

func Test_turn_addFleet(t *testing.T) {
	u := newTestUniverse(t, SingleUnitScenario())
	player, scout := u.Player(1), u.Fleet("Long Range Scout #1")
	u.Game.buildMaps(u.Game.Players)
	require.Equal(t, 1, scout.Num)

	// a fleet destroyed earlier in the turn still has messages pointing to it by number,
	// so a fleet built this turn shouldn't take its number
	u.Game.deleteFleet(scout)
	token := ShipToken{DesignNum: scout.Tokens[0].DesignNum, Quantity: 1, design: scout.Tokens[0].design}
	fleet, err := u.turn.addFleet(player, scout.Position, token, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, fleet.Num)
}
